package main

import (
	"fmt"
	"net/http"
	"testing"

	"todoapp/internal/db"
)

// cleanupCategories 删除测试期间新建的分类（cleanTables 不清 categories，避免默认分类被误删后各用例计数漂移）
func cleanupCategories(t *testing.T, userID int, createdNames []string) {
	t.Helper()
	t.Cleanup(func() {
		list, err := db.GetCategories(db.DB, userID)
		if err != nil {
			return
		}
		for _, c := range list {
			for _, n := range createdNames {
				if c.Name == n {
					_, _ = db.DeleteCategory(userID, c.ID)
				}
			}
		}
	})
}

// TestCategoryAPI 分类 CRUD 全链路：列表/新增/重名/空名/更名/删除（任务归零）
func TestCategoryAPI(t *testing.T) {
	cleanTables(t)
	userID := userIDByEmail(t, "user@test.local")
	intID := int(userID)
	cleanupCategories(t, intID, []string{"测试分类A", "测试分类A改"})

	// 默认三分类（CreateUser 种子）
	_, out := doJSON(t, http.MethodGet, "/api/v1/categories", userTok, nil)
	if resp := out; resp == nil {
		t.Fatalf("GET categories 响应为空")
	}
	cats, ok := out["data"].([]interface{})
	if !ok || len(cats) != 3 {
		t.Fatalf("新用户应预装 3 个默认分类, got %v", out["data"])
	}

	// 新增
	resp, out := doJSON(t, http.MethodPost, "/api/v1/categories", userTok, map[string]string{"name": "测试分类A"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("新增分类应 201, got %d %v", resp.StatusCode, out)
	}
	newCat := dataMap(out)
	catID, _ := newCat["id"].(float64)
	if catID <= 0 {
		t.Fatalf("新增分类应返回 ID: %v", out)
	}

	// 重名 409
	resp, _ = doJSON(t, http.MethodPost, "/api/v1/categories", userTok, map[string]string{"name": "测试分类A"})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("重名分类应 409, got %d", resp.StatusCode)
	}
	// 空名 400
	resp, _ = doJSON(t, http.MethodPost, "/api/v1/categories", userTok, map[string]string{"name": "  "})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("空分类名应 400, got %d", resp.StatusCode)
	}

	// 更名成功
	resp, out = doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/categories/%v", int64(catID)), userTok, map[string]string{"name": "测试分类A改"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("更名应 200, got %d %v", resp.StatusCode, out)
	}
	// 更名撞已有名 409
	resp, _ = doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/categories/%v", int64(catID)), userTok, map[string]string{"name": "工作"})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("更名撞已有名应 409, got %d", resp.StatusCode)
	}
	// 不存在的分类 404
	resp, _ = doJSON(t, http.MethodDelete, "/api/v1/categories/999999", userTok, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("删除不存在分类应 404, got %d", resp.StatusCode)
	}

	// 给该分类挂 2 个任务后删除：应归零并回执 tasks_reassigned
	t1 := createTaskViaAPI(t, userTok, "分类删除任务1")
	t2 := createTaskViaAPI(t, userTok, "分类删除任务2")
	for _, taskID := range []interface{}{t1["id"], t2["id"]} {
		resp, out = doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/tasks/%v", taskID), userTok,
			map[string]interface{}{"category_id": catID})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("任务挂分类应 200, got %d %v", resp.StatusCode, out)
		}
	}
	resp, out = doJSON(t, http.MethodDelete, fmt.Sprintf("/api/v1/categories/%v", int64(catID)), userTok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("删除分类应 200, got %d %v", resp.StatusCode, out)
	}
	if n, _ := dataMap(out)["tasks_reassigned"].(float64); n != 2 {
		t.Errorf("删除分类应归零 2 个任务, got %v", out["data"])
	}
	// 任务已归"未分类"
	resp, out = doJSON(t, http.MethodGet, "/api/v1/tasks", userTok, nil)
	_ = resp
	tasks, ok := dataMap(out)["tasks"].([]interface{})
	if !ok {
		t.Fatalf("任务列表解析失败: %v", out)
	}
	for _, raw := range tasks {
		task, _ := raw.(map[string]interface{})
		if task["title"] == "分类删除任务1" || task["title"] == "分类删除任务2" {
			if cid, _ := task["category_id"].(float64); cid != 0 {
				t.Errorf("删除分类后任务应归未分类(0), got %v", task["category_id"])
			}
		}
	}
}

// TestTaskAPICategoryValidation REST 严格通道：任务携带的分类必须属于当前用户
func TestTaskAPICategoryValidation(t *testing.T) {
	cleanTables(t)
	userID := userIDByEmail(t, "user@test.local")
	intID := int(userID)
	created, err := db.CreateCategory(intID, "严格校验分类")
	if err != nil {
		t.Fatalf("建分类失败: %v", err)
	}
	cleanupCategories(t, intID, []string{"严格校验分类"})

	// POST 携带合法分类
	resp, out := doJSON(t, http.MethodPost, "/api/v1/tasks", userTok,
		map[string]interface{}{"title": "带分类任务", "category_id": created.ID})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("携带合法分类创建任务应 201, got %d %v", resp.StatusCode, out)
	}
	task := dataMap(out)
	if cid, _ := task["category_id"].(float64); int64(cid) != created.ID {
		t.Errorf("任务应带 category_id=%d, got %v", created.ID, task["category_id"])
	}

	// POST 携带不属于任何用户的分类 ID → 400
	resp, out = doJSON(t, http.MethodPost, "/api/v1/tasks", userTok,
		map[string]interface{}{"title": "坏分类任务", "category_id": 999999})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("非法分类 ID 应 400, got %d %v", resp.StatusCode, out)
	}

	// GET 按分类过滤
	otherUserID := userIDByEmail(t, "user2@test.local")
	otherCat, err := db.CreateCategory(int(otherUserID), "用户B分类")
	if err != nil {
		t.Fatalf("给用户B建分类失败: %v", err)
	}
	_ = otherCat
	// B 的分类 ID 对 A 非法（越权引用）
	resp, out = doJSON(t, http.MethodPost, "/api/v1/tasks", userTok,
		map[string]interface{}{"title": "越权分类任务", "category_id": otherCat.ID})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("引用他人分类应 400, got %d %v", resp.StatusCode, out)
	}

	// PATCH 归零（清分类）合法
	tid, _ := task["id"].(float64)
	resp, out = doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/tasks/%v", int64(tid)), userTok,
		map[string]interface{}{"category_id": 0})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("PATCH 归零分类应 200, got %d %v", resp.StatusCode, out)
	}
	// PATCH 携带非法分类 → 400
	resp, out = doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/tasks/%v", int64(tid)), userTok,
		map[string]interface{}{"category_id": 888888})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("PATCH 非法分类应 400, got %d %v", resp.StatusCode, out)
	}
}

// TestSyncCategoryTolerance 同步通道容错：delta 携带"已删除/不存在"的分类落回未分类，
// 不拒绝该条 delta（避免离线期间分类被他端删除造成任务编辑滞留队列）
func TestSyncCategoryTolerance(t *testing.T) {
	cleanTables(t)
	userID := userIDByEmail(t, "user@test.local")

	// 1) insert 携带不存在的分类 → 任务仍创建，category_id 归 0
	resp, out := syncChanges(t, userTok, 0, []map[string]interface{}{{
		"local_id": "cat-tol-a", "op": "insert",
		"payload":        map[string]interface{}{"title": "容错任务", "category_id": float64(999999)},
		"client_version": 0,
	}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("携带非法分类的 insert 不应失败, got %d %v", resp.StatusCode, out)
	}
	var catID int64
	if err := db.DB.QueryRow("SELECT category_id FROM tasks WHERE local_id = 'cat-tol-a'").Scan(&catID); err != nil {
		t.Fatalf("读任务分类失败: %v", err)
	}
	if catID != 0 {
		t.Errorf("不存在的分类应落回未分类(0), got %d", catID)
	}

	// 2) 建合法分类并挂任务，删除分类后再发携带旧 ID 的 update → 容错落 0，delta 正常回执
	created, err := db.CreateCategory(int(userID), "容错分类")
	if err != nil {
		t.Fatalf("建分类失败: %v", err)
	}
	t.Cleanup(func() { _, _ = db.DeleteCategory(int(userID), created.ID) })

	upd := map[string]interface{}{
		"local_id": "cat-tol-a", "op": "update",
		"payload": map[string]interface{}{
			"id": 0, "title": "容错任务改", "category_id": created.ID,
		},
		"client_version": 0,
	}
	// 先让任务有 server_id：重发 insert（幂等回执）再取 server_changes 的 ID
	resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{
		{
			"local_id": "cat-tol-a", "op": "insert",
			"payload": map[string]interface{}{"title": "容错任务", "category_id": created.ID}, "client_version": 0,
		},
	})
	serverID := int64(0)
	for _, raw := range toSlice(out["server_changes"]) {
		sc, _ := raw.(map[string]interface{})
		if sc["local_id"] == "cat-tol-a" {
			serverID = toInt64(sc["id"])
		}
	}
	if serverID == 0 {
		// insert 幂等重发走 client_changes 回执
		for _, raw := range toSlice(out["client_changes"]) {
			cc, _ := raw.(map[string]interface{})
			if cc["local_id"] == "cat-tol-a" {
				serverID = toInt64(cc["server_id"])
			}
		}
	}
	if serverID == 0 {
		t.Fatalf("未取到任务 server_id: %v", out)
	}
	upd["payload"].(map[string]interface{})["id"] = serverID
	// 删除分类：任务归零
	if _, err := db.DeleteCategory(int(userID), created.ID); err != nil {
		t.Fatalf("删分类失败: %v", err)
	}
	// 携带已删分类的 update delta：容错落 0，回执正常（无 validation_error）
	resp, out = syncChanges(t, userTok, 0, []map[string]interface{}{upd})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("携带已删分类的 update 不应失败, got %d %v", resp.StatusCode, out)
	}
	for _, raw := range toSlice(out["client_changes"]) {
		cc, _ := raw.(map[string]interface{})
		if cc["local_id"] == "cat-tol-a" && cc["reason"] == "validation_error" {
			t.Fatalf("已删分类不应触发 validation_error: %v", out)
		}
	}
	var finalCat int64
	if err := db.DB.QueryRow("SELECT category_id FROM tasks WHERE id = ?", serverID).Scan(&finalCat); err != nil {
		t.Fatalf("读任务分类失败: %v", err)
	}
	if finalCat != 0 {
		t.Errorf("已删分类应容错落 0, got %d", finalCat)
	}
}

// TestTaskAPICategoryFilter GET /tasks?category= 过滤
func TestTaskAPICategoryFilter(t *testing.T) {
	cleanTables(t)
	userID := userIDByEmail(t, "user@test.local")
	intID := int(userID)
	created, err := db.CreateCategory(intID, "过滤分类")
	if err != nil {
		t.Fatalf("建分类失败: %v", err)
	}
	cleanupCategories(t, intID, []string{"过滤分类"})

	t1 := createTaskViaAPI(t, userTok, "过滤命中任务")
	resp, out := doJSON(t, http.MethodPatch, fmt.Sprintf("/api/v1/tasks/%v", t1["id"]), userTok,
		map[string]interface{}{"category_id": created.ID})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("任务挂分类应 200, got %d %v", resp.StatusCode, out)
	}
	_ = out

	// 按分类命中
	_, out = doJSON(t, http.MethodGet, "/api/v1/tasks?category="+fmt.Sprintf("%d", created.ID), userTok, nil)
	if tasks, ok := dataMap(out)["tasks"].([]interface{}); !ok || len(tasks) != 1 {
		t.Fatalf("分类过滤应命中 1 条, got %v", out["data"])
	}
	// 未分类（0）：cleanTables 后仅新任务可能命中——"过滤命中任务"已挂分类，其余默认未分类
	_, out = doJSON(t, http.MethodGet, "/api/v1/tasks?category=0", userTok, nil)
	none, _ := dataMap(out)["tasks"].([]interface{})
	for _, raw := range none {
		task, _ := raw.(map[string]interface{})
		if task["title"] == "过滤命中任务" {
			t.Errorf("未分类过滤不应命中已挂分类任务: %v", out)
		}
	}
	// 全量（cleanTables 后本测试共 1 个任务）
	_, out = doJSON(t, http.MethodGet, "/api/v1/tasks?category=all", userTok, nil)
	if tasks, ok := dataMap(out)["tasks"].([]interface{}); !ok || len(tasks) != 1 {
		t.Fatalf("category=all 应返回全量 1 条, got %v", out["data"])
	}
}

// toSlice 安全将 interface{} 转为 []interface{}
func toSlice(v interface{}) []interface{} {
	if list, ok := v.([]interface{}); ok {
		return list
	}
	return nil
}

// toInt64 安全将 JSON 数值（float64）转为 int64
func toInt64(v interface{}) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}
