package db

import (
	"database/sql"
	"testing"
	"time"
)

// TestDeriveCompletedAt 覆盖状态迁移推导矩阵（完成时间的唯一事实源）
func TestDeriveCompletedAt(t *testing.T) {
	now := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		oldStatus  string
		newStatus  string
		hasStatus  bool
		wantNil    bool
		wantValue  string
		wantClear  bool
	}{
		{"非done转done记录时间", "todo", "done", true, false, now.UTC().Format(time.RFC3339), false},
		{"in_progress转done记录时间", "in_progress", "done", true, false, now.UTC().Format(time.RFC3339), false},
		{"done转非done清除", "done", "todo", true, false, "", true},
		{"done转archived清除", "done", "archived", true, false, "", true},
		{"done保持done保留原值", "done", "done", true, true, "", false},
		{"非done保持非done不动", "todo", "todo", true, true, "", false},
		{"本次不改状态一律保留", "done", "", false, true, "", false},
	}
	for _, c := range cases {
		got := DeriveCompletedAt(c.oldStatus, c.newStatus, c.hasStatus, now)
		if c.wantNil {
			if got != nil {
				t.Errorf("%s: 期望保留原值(nil), got %q", c.name, *got)
			}
			continue
		}
		if got == nil {
			t.Errorf("%s: 期望 %q, got nil", c.name, c.wantValue)
			continue
		}
		if *got != c.wantValue {
			t.Errorf("%s: 期望 %q, got %q", c.name, c.wantValue, *got)
		}
	}
}

// TestCreateTaskFullDoneStampsCompletedAt 创建即 done 的任务由服务端记完成时间
func TestCreateTaskFullDoneStampsCompletedAt(t *testing.T) {
	setupTestDB(t)
	userID := int(createTestUser(t, "comp-create@test.com", "user"))

	doneID, err := CreateTaskFull(userID, "comp-done", "完成态", "", "done", "medium", "", 0)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}
	todoID, err := CreateTaskFull(userID, "comp-todo", "普通态", "", "todo", "medium", "", 0)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	var doneCompleted, todoCompleted sql.NullString
	if err := DB.QueryRow("SELECT completed_at FROM tasks WHERE id = ?", doneID).Scan(&doneCompleted); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if !doneCompleted.Valid || doneCompleted.String == "" {
		t.Errorf("done 任务创建即应记完成时间, got %v", doneCompleted)
	}
	if err := DB.QueryRow("SELECT completed_at FROM tasks WHERE id = ?", todoID).Scan(&todoCompleted); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if todoCompleted.Valid {
		t.Errorf("todo 任务不应有完成时间, got %v", todoCompleted)
	}
}

// TestUpdateTaskFullCompletedAtLifecycle 完成→取消完成的往返清除语义
func TestUpdateTaskFullCompletedAtLifecycle(t *testing.T) {
	setupTestDB(t)
	userID := int(createTestUser(t, "comp-life@test.com", "user"))

	taskID, err := CreateTaskFull(userID, "comp-life", "生命周期", "", "todo", "medium", "", 0)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// todo → done：记完成时间
	if err := UpdateTaskFull(taskID, userID, "", "", "done", "", "", false, nil); err != nil {
		t.Fatalf("标记完成失败: %v", err)
	}
	var first sql.NullString
	if err := DB.QueryRow("SELECT completed_at FROM tasks WHERE id = ?", taskID).Scan(&first); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if !first.Valid {
		t.Fatalf("done 任务应有完成时间")
	}

	// done → todo：清除完成时间
	if err := UpdateTaskFull(taskID, userID, "", "", "todo", "", "", false, nil); err != nil {
		t.Fatalf("取消完成失败: %v", err)
	}
	var cleared sql.NullString
	if err := DB.QueryRow("SELECT completed_at FROM tasks WHERE id = ?", taskID).Scan(&cleared); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if cleared.Valid {
		t.Errorf("取消完成后完成时间应被清除, got %v", cleared)
	}

	// 再完成一次：记新的完成时间（不沿用旧值）
	if err := UpdateTaskFull(taskID, userID, "", "", "done", "", "", false, nil); err != nil {
		t.Fatalf("再次完成失败: %v", err)
	}
	var second sql.NullString
	if err := DB.QueryRow("SELECT completed_at FROM tasks WHERE id = ?", taskID).Scan(&second); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if !second.Valid {
		t.Errorf("再次完成应记录完成时间")
	}

	// 不改状态仅改标题：完成时间保持
	if err := UpdateTaskFull(taskID, userID, "改名", "", "", "", "", false, nil); err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	var kept sql.NullString
	if err := DB.QueryRow("SELECT completed_at FROM tasks WHERE id = ?", taskID).Scan(&kept); err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if !kept.Valid || kept.String != second.String {
		t.Errorf("不改状态时完成时间应保持原值, got %v want %v", kept, second)
	}
}
