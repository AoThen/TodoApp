package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// syncChanges 构造 sync 请求体。
func syncChanges(t *testing.T, token string, lastSyncAt string, changes []map[string]interface{}) (*http.Response, map[string]interface{}) {
	t.Helper()
	body := map[string]interface{}{"last_sync_at": lastSyncAt, "changes": changes}
	return doJSON(t, http.MethodPost, "/api/v1/sync", token, body)
}

func insertChange(localID, title string) map[string]interface{} {
	return map[string]interface{}{
		"local_id": localID, "op": "insert",
		"payload":        map[string]interface{}{"title": title, "description": "sync", "status": "todo", "priority": "medium"},
		"client_version": 0,
	}
}

func TestSyncIncrementalByLastSyncAt(t *testing.T) {
	cleanTables(t)
	// 第一轮：插入 A，记录服务端游标
	resp, out := syncChanges(t, userTok, "", []map[string]interface{}{insertChange("local-inc-a", "增量A")})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("首次 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	cursor, _ := out["last_sync_at"].(string)
	if cursor == "" {
		t.Fatalf("sync 应返回 last_sync_at 游标: %v", out)
	}

	// SQLite 时间戳为秒级精度，等待 1s 保证 updated_at 推进，避免增量断言抖动
	time.Sleep(1100 * time.Millisecond)

	// 第二轮：插入 B
	if resp, out = syncChanges(t, userTok, "", []map[string]interface{}{insertChange("local-inc-b", "增量B")}); resp.StatusCode != http.StatusOK {
		t.Fatalf("第二次 sync 应 200, got %d %v", resp.StatusCode, out)
	}

	// 用旧游标拉增量：B 必须返回；A 与游标同一秒内提交，按 >= 语义可能重复下发
	// （秒级精度边界，客户端按 server_id 幂等回放，重复无害）
	resp, out = syncChanges(t, userTok, cursor, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("增量 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	serverChanges, _ := out["server_changes"].([]interface{})
	if len(serverChanges) < 1 || len(serverChanges) > 2 {
		t.Fatalf("增量拉取应含 1~2 条变更, got %d: %v", len(serverChanges), out)
	}
	foundB := false
	for _, raw := range serverChanges {
		change, _ := raw.(map[string]interface{})
		if change["title"] == "增量B" {
			foundB = true
		}
	}
	if !foundB {
		t.Errorf("增量变更应包含 增量B, got %v", serverChanges)
	}
}

func TestSyncDeleteOp(t *testing.T) {
	cleanTables(t)
	resp, out := syncChanges(t, userTok, "", []map[string]interface{}{insertChange("local-del", "待删除")})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("insert sync 应 200, got %d %v", resp.StatusCode, out)
	}
	serverChanges, _ := out["server_changes"].([]interface{})
	if len(serverChanges) != 1 {
		t.Fatalf("应返回 1 条 server_change: %v", out)
	}
	change, _ := serverChanges[0].(map[string]interface{})
	serverID, _ := change["id"].(float64)
	if serverID == 0 {
		// 兼容 payload 内嵌 id 的响应结构
		if payload, _ := change["payload"].(map[string]interface{}); payload != nil {
			serverID, _ = payload["id"].(float64)
		}
	}
	if serverID == 0 {
		t.Fatalf("server_change 应含任务 id: %v", change)
	}

	// 通过 REST 确认任务可见后，用 sync delete 删除
	delChange := map[string]interface{}{
		"local_id": "local-del", "op": "delete",
		"payload":        map[string]interface{}{"id": serverID},
		"client_version": 1,
	}
	resp, out = syncChanges(t, userTok, "", []map[string]interface{}{delChange})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete sync 应 200, got %d %v", resp.StatusCode, out)
	}

	// 任务应被软删除：列表不可见
	_, out = doJSON(t, http.MethodGet, "/api/v1/tasks", userTok, nil)
	tasks, _ := dataMap(out)["tasks"].([]interface{})
	if len(tasks) != 0 {
		t.Errorf("delete 同步后任务应不可见, got %v", tasks)
	}
}

func TestSyncBatchChanges(t *testing.T) {
	cleanTables(t)
	changes := make([]map[string]interface{}, 0, 30)
	for i := 0; i < 30; i++ {
		changes = append(changes, insertChange(fmt.Sprintf("local-batch-%d", i), fmt.Sprintf("批量任务%d", i)))
	}
	resp, out := syncChanges(t, userTok, "", changes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("批量 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	clientChanges, _ := out["client_changes"].([]interface{})
	if len(clientChanges) != 30 {
		t.Errorf("批量 30 条变更应全部确认, got %d", len(clientChanges))
	}
	_, out = doJSON(t, http.MethodGet, "/api/v1/tasks?page=1&page_size=100", userTok, nil)
	tasks, _ := dataMap(out)["tasks"].([]interface{})
	if len(tasks) != 30 {
		t.Errorf("批量同步后应有 30 个任务, got %d", len(tasks))
	}
}

// TestSyncPoisonDeltaSkipped 验证指向不存在任务的 delta 被跳过而非阻塞整批同步
func TestSyncPoisonDeltaSkipped(t *testing.T) {
	cleanTables(t)
	changes := []map[string]interface{}{
		insertChange("local-poison-a", "毒丸前"),
		{
			"local_id": "local-poison-bad", "op": "update",
			"payload":        map[string]interface{}{"id": 999999, "title": "幽灵更新"},
			"client_version": 1,
		},
		insertChange("local-poison-c", "毒丸后"),
	}
	resp, out := syncChanges(t, userTok, "", changes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("含毒丸 delta 的同步应 200 并跳过坏数据, got %d: %v", resp.StatusCode, out)
	}
	clientChanges, _ := out["client_changes"].([]interface{})
	if len(clientChanges) != 3 {
		t.Fatalf("三条 delta 均应有回执, got %d: %v", len(clientChanges), out)
	}
	badReceipt, _ := clientChanges[1].(map[string]interface{})
	if sid, _ := badReceipt["server_id"].(float64); sid != 0 {
		t.Errorf("毒丸 delta 回执 server_id 应为 0, got %v", badReceipt)
	}
	if badReceipt["reason"] != "not_found" {
		t.Errorf("指向不存在任务的 delta 应回执 reason=not_found, got %v", badReceipt["reason"])
	}
	_, out = doJSON(t, http.MethodGet, "/api/v1/tasks?page=1&page_size=100", userTok, nil)
	tasks, _ := dataMap(out)["tasks"].([]interface{})
	if len(tasks) != 2 {
		t.Errorf("正常 delta 应照常落库（2 条）, got %d: %v", len(tasks), out)
	}
}

// TestSyncInvalidValuesRejected 验证携带非法枚举/超长标题/坏日期的 delta 被单条拒绝回执，
// 不阻塞同批正常变更（PATCH 严格 400 由 TestTaskPatchInvalidFields 覆盖）
func TestSyncInvalidValuesRejected(t *testing.T) {
	cleanTables(t)
	changes := []map[string]interface{}{
		{
			"local_id": "local-inv-status", "op": "insert",
			"payload":        map[string]interface{}{"title": "状态越界", "status": "DONE", "priority": "medium"},
			"client_version": 0,
		},
		{
			"local_id": "local-inv-prio", "op": "insert",
			"payload":        map[string]interface{}{"title": "优先级越界", "status": "todo", "priority": "urgent"},
			"client_version": 0,
		},
		{
			"local_id": "local-inv-title", "op": "insert",
			"payload":        map[string]interface{}{"title": strings.Repeat("长", 201), "status": "todo", "priority": "medium"},
			"client_version": 0,
		},
		{
			"local_id": "local-inv-due", "op": "insert",
			"payload":        map[string]interface{}{"title": "坏日期", "status": "todo", "priority": "medium", "due_at": "not-a-date"},
			"client_version": 0,
		},
		{
			"local_id": "local-inv-empty-title", "op": "insert",
			"payload":        map[string]interface{}{"status": "todo", "priority": "medium"},
			"client_version": 0,
		},
		insertChange("local-inv-ok", "正常任务"),
	}
	resp, out := syncChanges(t, userTok, "", changes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("含非法 delta 的同步仍应 200（不阻塞整批）, got %d %v", resp.StatusCode, out)
	}
	clientChanges, _ := out["client_changes"].([]interface{})
	if len(clientChanges) != 6 {
		t.Fatalf("6 条 delta 均应有回执, got %d: %v", len(clientChanges), out)
	}
	// 前 5 条非法变更：server_id=0 + reason=validation_error 回执
	for i := 0; i < 5; i++ {
		cc, _ := clientChanges[i].(map[string]interface{})
		if cc == nil {
			t.Fatalf("client_change[%d] 结构异常: %v", i, clientChanges[i])
		}
		if sid, _ := cc["server_id"].(float64); sid != 0 {
			t.Errorf("非法 delta %s 应回执 server_id=0, got %v", cc["local_id"], cc)
		}
		if cc["reason"] != "validation_error" {
			t.Errorf("非法 delta %s 应回执 reason=validation_error, got %v", cc["local_id"], cc["reason"])
		}
	}
	// 第 6 条正常变更：拿到真实 server_id
	if cc, _ := clientChanges[5].(map[string]interface{}); cc == nil {
		t.Fatalf("client_change[5] 结构异常: %v", clientChanges[5])
	} else if sid, _ := cc["server_id"].(float64); sid == 0 {
		t.Errorf("正常 delta 应拿到 server_id>0, got %v", cc)
	}

	// 仅正常任务入库，非法值未污染数据库
	_, out = doJSON(t, http.MethodGet, "/api/v1/tasks?page=1&page_size=100", userTok, nil)
	if tasks, _ := dataMap(out)["tasks"].([]interface{}); len(tasks) != 1 {
		t.Errorf("应仅入库 1 个任务, got %d: %v", len(tasks), out)
	}

	// 更新路径同样拒绝非法枚举值
	serverID := clientChanges[5].(map[string]interface{})["server_id"].(float64)
	updResp, updOut := syncChanges(t, userTok, "", []map[string]interface{}{
		{
			"local_id": "local-inv-upd", "op": "update",
			"payload":        map[string]interface{}{"id": serverID, "status": "ARCHIVED!"},
			"client_version": 1,
		},
	})
	if updResp.StatusCode != http.StatusOK {
		t.Fatalf("含非法 update 的同步应 200, got %d %v", updResp.StatusCode, updOut)
	}
	updChanges, _ := updOut["client_changes"].([]interface{})
	if len(updChanges) != 1 {
		t.Fatalf("update 应回执 1 条, got %v", updChanges)
	}
	if cc, _ := updChanges[0].(map[string]interface{}); cc == nil || cc["server_id"].(float64) != serverID {
		t.Errorf("非法 update 应回执真实 server_id（旧客户端据此保留任务），got %v", updChanges[0])
	} else if cc["reason"] != "validation_error" {
		t.Errorf("非法 update 应回执 reason=validation_error, got %v", cc["reason"])
	}
}

// TestTaskPatchInvalidFields 验证 REST PATCH 对非法 status/priority/标题 严格 400
func TestTaskPatchInvalidFields(t *testing.T) {
	cleanTables(t)
	task := createTaskViaAPI(t, userTok, "待PATCH任务")
	taskID := task["id"].(float64)

	cases := []map[string]interface{}{
		{"status": "DONE"},
		{"priority": "urgent"},
		{"title": strings.Repeat("长", 201)},
		{"due_at": "not-a-date"},
	}
	for i, body := range cases {
		resp, out := doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/tasks/%v", taskID), userTok, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("case %d (%v) 应 400, got %d %v", i, body, resp.StatusCode, out)
		}
	}

	// 合法 PATCH 不受影响
	resp, out := doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/tasks/%v", taskID), userTok, map[string]interface{}{
		"status": "done", "priority": "high",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("合法 PATCH 应 200, got %d %v", resp.StatusCode, out)
	}
}

// TestSyncConflictCarriesOptionsAndFields 验证冲突回执携带解决选项与字段级明细
func TestSyncConflictCarriesOptionsAndFields(t *testing.T) {
	cleanTables(t)
	resp, out := syncChanges(t, userTok, "", []map[string]interface{}{insertChange("local-cf", "冲突标题")})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("insert sync 应 200, got %d: %v", resp.StatusCode, out)
	}
	serverChanges, _ := out["server_changes"].([]interface{})
	if len(serverChanges) != 1 {
		t.Fatalf("应返回 1 条 server_change: %v", out)
	}
	change, _ := serverChanges[0].(map[string]interface{})
	serverID, _ := change["id"].(float64)

	// 版本号故意落后（服务端已是 1），制造 intelligent_merge 冲突
	upd := map[string]interface{}{
		"local_id": "local-cf", "op": "update",
		"payload":        map[string]interface{}{"id": serverID, "title": "客户端标题"},
		"client_version": 0,
	}
	resp, out = syncChanges(t, userTok, "", []map[string]interface{}{upd})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("冲突更新应 200, got %d: %v", resp.StatusCode, out)
	}
	conflicts, _ := out["conflicts"].([]interface{})
	if len(conflicts) != 1 {
		t.Fatalf("应产生 1 条冲突, got %d: %v", len(conflicts), out)
	}
	c0, _ := conflicts[0].(map[string]interface{})
	opts, _ := c0["options"].([]interface{})
	if len(opts) != 3 {
		t.Errorf("intelligent_merge 冲突应含 3 个解决选项, got %v", c0["options"])
	}
	fieldConf, _ := c0["conflicts"].([]interface{})
	if len(fieldConf) != 1 {
		t.Fatalf("应含 1 条字段级冲突明细, got %v", c0["conflicts"])
	}
	f0, _ := fieldConf[0].(map[string]interface{})
	if f0["field_name"] != "title" {
		t.Errorf("字段级冲突应为 title, got %v", f0)
	}
	if f0["server_value"] != "冲突标题" || f0["client_value"] != "客户端标题" {
		t.Errorf("字段级冲突应含双方值, got %v", f0)
	}
}
