package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"todoapp/internal/db"
)

// syncChanges 构造 sync 请求体。lastCursor 为 0 表示尚无基线（拉全量历史）。
func syncChanges(t *testing.T, token string, lastCursor int64, changes []map[string]interface{}) (*http.Response, map[string]interface{}) {
	t.Helper()
	body := map[string]interface{}{"last_cursor": lastCursor, "changes": changes}
	return doJSON(t, http.MethodPost, "/api/v1/sync", token, body)
}

func insertChange(localID, title string) map[string]interface{} {
	return map[string]interface{}{
		"local_id": localID, "op": "insert",
		"payload":        map[string]interface{}{"title": title, "description": "sync", "status": "todo", "priority": "medium"},
		"client_version": 0,
	}
}

func TestSyncPullFailureRollsBackAndDoesNotAcknowledge(t *testing.T) {
	cleanTables(t)
	id := userIDByEmail(t, "user@test.local")
	if _, err := db.DB.Exec(`INSERT INTO tasks (user_id, local_id, server_version, title, status, change_seq)
		VALUES (?, 'unreadable-task', 1, 'unreadable', NULL, 1)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AllocChangeSeq(db.DB, id); err != nil {
		t.Fatal(err)
	}
	pending := []map[string]interface{}{insertChange("pending-retry", "pending retry")}
	resp, body := syncChanges(t, userTok, 0, pending)
	if resp.StatusCode != http.StatusInternalServerError || body["last_cursor"] != nil || body["client_changes"] != nil {
		t.Fatalf("failed pull acknowledged changes: %d %v", resp.StatusCode, body)
	}
	var count int
	if err := db.DB.QueryRow(`SELECT COUNT(*) FROM tasks WHERE local_id = 'pending-retry'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed pull committed upload: count=%d error=%v", count, err)
	}
	if watermark, err := db.GetMaxChangeSeq(db.DB, id); err != nil || watermark != 1 {
		t.Fatalf("failed pull advanced watermark: %d %v", watermark, err)
	}
	if _, err := db.DB.Exec(`UPDATE tasks SET status = 'todo' WHERE local_id = 'unreadable-task'`); err != nil {
		t.Fatal(err)
	}
	resp, body = syncChanges(t, userTok, 0, pending)
	if resp.StatusCode != http.StatusOK || body["last_cursor"] != float64(2) {
		t.Fatalf("retry from unchanged cursor failed: %d %v", resp.StatusCode, body)
	}
	if changes, ok := body["server_changes"].([]interface{}); !ok || len(changes) != 2 {
		t.Fatalf("retry did not deliver both changes: %v", body)
	}
}

// TestSyncIncrementalByCursor 验证 per-user 单调序列游标：
// 游标 0 = 全量历史；旧游标重放 = 幂等重复下发（客户端按 server_id 回放无副作用）
func TestSyncIncrementalByCursor(t *testing.T) {
	cleanTables(t)
	// 第一轮：插入 A，记录服务端游标
	resp, out := syncChanges(t, userTok, 0, []map[string]interface{}{insertChange("local-inc-a", "增量A")})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("首次 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	cursor, _ := out["last_cursor"].(float64)
	if cursor < 1 {
		t.Fatalf("sync 应返回递增的 last_cursor 游标: %v", out)
	}

	// 第二轮：插入 B
	if resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{insertChange("local-inc-b", "增量B")}); resp.StatusCode != http.StatusOK {
		t.Fatalf("第二次 sync 应 200, got %d %v", resp.StatusCode, out)
	}

	// 用第一轮游标拉增量：A（幂等重放）与 B 都应下发
	resp, out = syncChanges(t, userTok, int64(cursor), nil)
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
	// 响应游标单调不回退
	if newCursor, _ := out["last_cursor"].(float64); newCursor < cursor {
		t.Errorf("last_cursor 应单调不减: old=%v new=%v", cursor, newCursor)
	}
}

// TestSyncCursorIsolatesUsers 验证变更序列按用户隔离：用户 B 的增量拉取看不到 A 的任务
func TestSyncCursorIsolatesUsers(t *testing.T) {
	cleanTables(t)
	// A 建任务并把游标推进到 1
	resp, out := syncChanges(t, userTok, 0, []map[string]interface{}{insertChange("local-isolate-a", "A 的任务")})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync 应 200, got %d %v", resp.StatusCode, out)
	}
	cursor, _ := out["last_cursor"].(float64)

	// B 使用 A 的游标数值：序列按用户隔离，B 自身无任何变更，拉取结果应为空
	if resp, out = syncChanges(t, user2Tok, int64(cursor), nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("用户 B 增量 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	if serverChanges, _ := out["server_changes"].([]interface{}); len(serverChanges) != 0 {
		t.Errorf("用户 B 不应看到 A 的任务: %v", out["server_changes"])
	}
}

func TestSyncDeleteOp(t *testing.T) {
	cleanTables(t)
	resp, out := syncChanges(t, userTok, 0, []map[string]interface{}{insertChange("local-del", "待删除")})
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
	resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{delChange})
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

// TestSyncUpdateOnSoftDeletedTaskRejected 验证被其他端软删任务的 update delta
// 以 already_deleted 拒绝：更新 echo 不复活已删任务，回执供客户端清理滞留 delta
func TestSyncUpdateOnSoftDeletedTaskRejected(t *testing.T) {
	cleanTables(t)
	resp, out := syncChanges(t, userTok, 0, []map[string]interface{}{insertChange("upd-dead", "待删任务")})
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
		t.Fatalf("server_change 应含任务 id: %v", out)
	}

	delChange := map[string]interface{}{
		"local_id": "upd-dead", "op": "delete",
		"payload":        map[string]interface{}{"id": serverID},
		"client_version": 1,
	}
	resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{delChange})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete sync 应 200, got %d %v", resp.StatusCode, out)
	}

	// 旧 CV 的 update delta（模拟离线端待发的编辑重发）：应被拒
	updChange := map[string]interface{}{
		"local_id": "upd-dead", "op": "update",
		"payload": map[string]interface{}{
			"id": serverID, "title": "离线编辑", "description": "", "status": "todo", "priority": "medium",
		},
		"client_version": 1,
	}
	resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{updChange})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("拒绝滞留 update 的 sync 仍应 200, got %d %v", resp.StatusCode, out)
	}
	clientChanges, _ := out["client_changes"].([]interface{})
	if len(clientChanges) != 1 {
		t.Fatalf("应回执 1 条拒绝变更: %v", out)
	}
	rr, _ := clientChanges[0].(map[string]interface{})
	if rr["reason"] != "already_deleted" {
		t.Errorf("拒绝原因应为 already_deleted, got %v", rr)
	}
	if sid, _ := rr["server_id"].(float64); sid != 0 {
		t.Errorf("拒绝回执 server_id 应为 0, got %v", rr)
	}

	// 任务保持软删态：更新 echo 不得复活（is_deleted 列驱动层为 bool 类型）
	var deleted bool
	if err := db.DB.QueryRow("SELECT is_deleted FROM tasks WHERE id=?", serverID).Scan(&deleted); err != nil {
		t.Fatalf("软删任务行应仍在: %v", err)
	}
	if !deleted {
		t.Errorf("update 被拒后任务不应被复活: is_deleted=%v", deleted)
	}
}

func TestSyncBatchChanges(t *testing.T) {
	cleanTables(t)
	changes := make([]map[string]interface{}, 0, 30)
	for i := 0; i < 30; i++ {
		changes = append(changes, insertChange(fmt.Sprintf("local-batch-%d", i), fmt.Sprintf("批量任务%d", i)))
	}
	resp, out := syncChanges(t, userTok, 0, changes)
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
	resp, out := syncChanges(t, userTok, 0, changes)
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

// TestSyncCompletedAtDerived 验证完成时间由服务端按状态迁移推导（唯一事实源）：
// todo→done 记时间、done→todo 清除、客户端携带的 completed_at 一律忽略、拉取结果随游标下发
func TestSyncCompletedAtDerived(t *testing.T) {
	cleanTables(t)
	// 创建任务（todo）
	resp, out := syncChanges(t, userTok, 0, []map[string]interface{}{insertChange("local-comp", "完成时间任务")})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("首次 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	serverChanges, _ := out["server_changes"].([]interface{})
	if len(serverChanges) != 1 {
		t.Fatalf("应返回 1 条 server_change: %v", out)
	}
	// 创建即 todo：完成时间应为空
	if ca, _ := serverChanges[0].(map[string]interface{})["completed_at"].(string); ca != "" {
		t.Errorf("todo 任务创建时完成时间应为空, got %q", ca)
	}

	// 取任务 ID
	id := int64(serverChanges[0].(map[string]interface{})["id"].(float64))

	// todo → done：服务端记完成时间；客户端伪造的 completed_at 被忽略
	updateChange := map[string]interface{}{
		"local_id": "local-comp", "op": "update",
		"payload": map[string]interface{}{
			"id": id, "status": "done",
			"completed_at": "2000-01-01T00:00:00Z", // 伪造值：必须被忽略
		},
		"client_version": 1,
	}
	resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{updateChange})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("更新 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	serverChanges, _ = out["server_changes"].([]interface{})
	if len(serverChanges) != 1 {
		t.Fatalf("应返回 1 条 server_change: %v", out)
	}
	echo, _ := serverChanges[0].(map[string]interface{})
	completedAt, _ := echo["completed_at"].(string)
	if completedAt == "" || completedAt == "2000-01-01T00:00:00Z" {
		t.Errorf("done 应记服务端时间而非客户端伪造值, got %q", completedAt)
	}

	// 增量拉取：完成时间随游标下发
	cursor, _ := out["last_cursor"].(float64)
	resp, out = syncChanges(t, userTok, int64(cursor), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("拉取 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	if len(out["server_changes"].([]interface{})) != 0 {
		t.Errorf("游标已推进后不应再拉取到变更, got %v", out["server_changes"])
	}

	// done → todo：清除完成时间
	clearChange := map[string]interface{}{
		"local_id": "local-comp", "op": "update",
		"payload":        map[string]interface{}{"id": id, "status": "todo"},
		"client_version": 2,
	}
	resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{clearChange})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("清除 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	serverChanges, _ = out["server_changes"].([]interface{})
	if len(serverChanges) != 1 {
		t.Fatalf("应返回 1 条 server_change: %v", out)
	}
	echo, _ = serverChanges[0].(map[string]interface{})
	if ca, _ := echo["completed_at"].(string); ca != "" {
		t.Errorf("取消完成后完成时间应清除, got %q", ca)
	}

	// 拉取结果同样携带清除后的空完成时间
	resp, out = syncChanges(t, userTok, int64(cursor), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("拉取 sync 应 200, got %d %v", resp.StatusCode, out)
	}
	pulled, _ := out["server_changes"].([]interface{})
	if len(pulled) != 1 {
		t.Fatalf("游标之前的清除变更应被拉取, got %v", out["server_changes"])
	}
	if ca, _ := pulled[0].(map[string]interface{})["completed_at"].(string); ca != "" {
		t.Errorf("拉取结果完成时间应为空, got %q", ca)
	}
}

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
	resp, out := syncChanges(t, userTok, 0, changes)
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
	updResp, updOut := syncChanges(t, userTok, 0, []map[string]interface{}{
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
	resp, out := syncChanges(t, userTok, 0, []map[string]interface{}{insertChange("local-cf", "冲突标题")})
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
	resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{upd})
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

func TestSyncRejectsBatchOverLimit(t *testing.T) {
	cleanTables(t)
	// 超过单批上限（500 条）的同步必须整体拒绝，且不得写库
	changes := make([]map[string]interface{}, 0, 501)
	for i := 0; i < 501; i++ {
		changes = append(changes, insertChange(fmt.Sprintf("bulk-%d", i), fmt.Sprintf("bulk %d", i)))
	}
	resp, out := syncChanges(t, userTok, 0, changes)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("超批上限应 400, got %d: %v", resp.StatusCode, out)
	}
	var count int
	if err := db.DB.QueryRow("SELECT COUNT(*) FROM tasks WHERE title LIKE 'bulk%'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("被拒批次不应写库: count=%d err=%v", count, err)
	}

	// 客户端分批后上限内的请求正常受理
	resp, out = syncChanges(t, userTok, 0, changes[:200])
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("分批后应受理: %d %v", resp.StatusCode, out)
	}
	var okCount int
	if err := db.DB.QueryRow("SELECT COUNT(*) FROM tasks WHERE title LIKE 'bulk%'").Scan(&okCount); err != nil || okCount != 200 {
		t.Fatalf("分批写入未落库: count=%d err=%v", okCount, err)
	}
}
