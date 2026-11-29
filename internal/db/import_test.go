package db

import "testing"

// TestBatchInsertTasksSkipsEmptyTitle 覆盖导入批量插入：
// 空标题行被跳过并计入 skipped，合法行正常落库，且返回值不再被事务遮蔽问题影响。
func TestBatchInsertTasksSkipsEmptyTitle(t *testing.T) {
	setupTestDB(t)
	uid := int(createTestUser(t, "{{EMAIL_import1}}", "user"))

	tasks := []map[string]interface{}{
		{"local_id": "imp-ok-1", "title": "任务一"},
		{"local_id": "imp-empty", "title": ""},
		{"local_id": "imp-ok-2", "title": "任务二", "status": "done", "priority": "high"},
	}

	ids, skipped, err := BatchInsertTasks(uid, tasks)
	if err != nil {
		t.Fatalf("批量插入失败: %v", err)
	}
	if skipped != 1 {
		t.Fatalf("期望跳过 1 条空标题, 实际 %d", skipped)
	}
	if len(ids) != 2 {
		t.Fatalf("期望插入 2 条, 实际 %d", len(ids))
	}

	var count int
	if err := DB.QueryRow("SELECT COUNT(*) FROM tasks WHERE user_id = ?", uid).Scan(&count); err != nil {
		t.Fatalf("查询任务数失败: %v", err)
	}
	if count != 2 {
		t.Fatalf("期望库中 2 条任务, 实际 %d", count)
	}
}
