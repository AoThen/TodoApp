package db

import "testing"

func createTaskForBatch(t *testing.T, userID int, localID, title string) int64 {
	t.Helper()
	id, err := CreateTask(userID, localID, title)
	if err != nil {
		t.Fatalf("创建任务 %s 失败: %v", title, err)
	}
	return id
}

func countRows(t *testing.T, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := DB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("统计查询失败 %q: %v", query, err)
	}
	return n
}

func TestBatchDeleteTasksOptimizedBasic(t *testing.T) {
	setupTestDB(t)
	uid := int(createTestUser(t, "batch@test.com", "user"))
	id1 := createTaskForBatch(t, uid, "b-1", "批量任务1")
	id2 := createTaskForBatch(t, uid, "b-2", "批量任务2")
	id3 := createTaskForBatch(t, uid, "b-3", "批量任务3")

	deleted, err := BatchDeleteTasksOptimized(uid, []int64{id1, id2})
	if err != nil {
		t.Fatalf("批量删除失败: %v", err)
	}
	if deleted != 2 {
		t.Errorf("应删除 2 条, got %d", deleted)
	}

	if remain := countRows(t, "SELECT COUNT(*) FROM tasks WHERE user_id = ? AND is_deleted = 0", uid); remain != 1 {
		t.Errorf("剩余未删除任务应为 1, got %d", remain)
	}
	if records := countRows(t, "SELECT COUNT(*) FROM deleted_tasks WHERE user_id = ?", uid); records != 2 {
		t.Errorf("deleted_tasks 回收站记录应为 2, got %d", records)
	}

	// 恢复 id3 未被误删
	var title string
	if err := DB.QueryRow("SELECT title FROM tasks WHERE id = ?", id3).Scan(&title); err != nil {
		t.Fatalf("未删除任务应仍可查询: %v", err)
	}
	if title != "批量任务3" {
		t.Errorf("未删除任务标题不符: %q", title)
	}
}

func TestBatchDeleteTasksOptimizedOwnership(t *testing.T) {
	setupTestDB(t)
	userA := int(createTestUser(t, "ba@test.com", "user"))
	userB := int(createTestUser(t, "bb@test.com", "user"))
	idB := createTaskForBatch(t, userB, "own-1", "B的任务")

	// A 不能删除 B 的任务
	deleted, err := BatchDeleteTasksOptimized(userA, []int64{idB})
	if err != nil {
		t.Fatalf("跨用户批量删除不应报错, got %v", err)
	}
	if deleted != 0 {
		t.Errorf("跨用户删除应跳过, got %d", deleted)
	}
	if remain := countRows(t, "SELECT COUNT(*) FROM tasks WHERE id = ? AND is_deleted = 0", idB); remain != 1 {
		t.Errorf("B 的任务不应被 A 删除")
	}
}

func TestBatchDeleteTasksOptimizedEmpty(t *testing.T) {
	setupTestDB(t)
	uid := int(createTestUser(t, "be@test.com", "user"))
	deleted, err := BatchDeleteTasksOptimized(uid, nil)
	if err != nil {
		t.Fatalf("空列表批量删除不应报错, got %v", err)
	}
	if deleted != 0 {
		t.Errorf("空列表应删除 0 条, got %d", deleted)
	}
}

func TestBatchDeleteTasksAliasMatches(t *testing.T) {
	setupTestDB(t)
	uid := int(createTestUser(t, "bf@test.com", "user"))
	id1 := createTaskForBatch(t, uid, "alias-1", "别名任务1")

	deleted, err := BatchDeleteTasks(uid, []int64{id1})
	if err != nil {
		t.Fatalf("BatchDeleteTasks 别名调用失败: %v", err)
	}
	if deleted != 1 {
		t.Errorf("别名调用应删除 1 条, got %d", deleted)
	}
}

// TestBatchOpsAllocateIndependentChangeSeq 固化 P0 不变量：
// 增量拉取按 `change_seq > cursor` 分页，多条任务共享同一 seq 时跨页边界会漏拉，
// 因此任何批量写路径必须逐任务分配独立 seq。分类归零路径见
// TestCategoryDeleteReassignsTasks；此处覆盖批量删除与导入两条路径。
func TestBatchOpsAllocateIndependentChangeSeq(t *testing.T) {
	const n = 5

	t.Run("批量删除逐任务独立seq", func(t *testing.T) {
		setupTestDB(t)
		uid := int(createTestUser(t, "{{EMAIL_seqdel}}", "user"))
		ids := make([]int64, 0, n)
		for i := 0; i < n; i++ {
			ids = append(ids, createTaskForBatch(t, uid, "seqdel-"+string(rune('a'+i)), "批量删除任务"))
		}
		maxBefore, err := GetMaxChangeSeq(DB, uid)
		if err != nil {
			t.Fatalf("读水位失败: %v", err)
		}
		if _, err := BatchDeleteTasksOptimized(uid, ids); err != nil {
			t.Fatalf("批量删除失败: %v", err)
		}

		var distinct, total int
		if err := DB.QueryRow(
			"SELECT COUNT(DISTINCT change_seq), COUNT(*) FROM tasks WHERE user_id = ? AND is_deleted = 1 AND change_seq > ?",
			uid, maxBefore,
		).Scan(&distinct, &total); err != nil {
			t.Fatalf("统计删除序列失败: %v", err)
		}
		if total != n || distinct != n {
			t.Errorf("批量删除任务应各占一个独立变更序列: total=%d distinct=%d", total, distinct)
		}
	})

	t.Run("导入逐任务独立seq", func(t *testing.T) {
		setupTestDB(t)
		uid := int(createTestUser(t, "{{EMAIL_seqimp}}", "user"))
		maxBefore, err := GetMaxChangeSeq(DB, uid)
		if err != nil {
			t.Fatalf("读水位失败: %v", err)
		}
		tasks := make([]map[string]interface{}, 0, n)
		for i := 0; i < n; i++ {
			tasks = append(tasks, map[string]interface{}{
				"local_id": "seqimp-" + string(rune('a'+i)),
				"title":    "导入任务",
			})
		}
		ids, skipped, err := BatchInsertTasks(uid, tasks)
		if err != nil {
			t.Fatalf("批量导入失败: %v", err)
		}
		if skipped != 0 || len(ids) != n {
			t.Fatalf("导入应写入 %d 条, got inserted=%d skipped=%d", n, len(ids), skipped)
		}

		var distinct, total int
		if err := DB.QueryRow(
			"SELECT COUNT(DISTINCT change_seq), COUNT(*) FROM tasks WHERE user_id = ? AND change_seq > ?",
			uid, maxBefore,
		).Scan(&distinct, &total); err != nil {
			t.Fatalf("统计导入序列失败: %v", err)
		}
		if total != n || distinct != n {
			t.Errorf("导入任务应各占一个独立变更序列: total=%d distinct=%d", total, distinct)
		}
	})
}

// TestBatchDeleteBumpsServerVersion 回归：批量软删与单条删除一致，必须递增 server_version
func TestBatchDeleteBumpsServerVersion(t *testing.T) {
	setupTestDB(t)
	uid := int(createTestUser(t, "bump-batch@test.com", "user"))
	id1 := createTaskForBatch(t, uid, "bv-1", "批量版本1")
	id2 := createTaskForBatch(t, uid, "bv-2", "批量版本2")

	versionOf := func(taskID int64) int64 {
		t.Helper()
		var v int64
		if err := DB.QueryRow("SELECT server_version FROM tasks WHERE id=?", taskID).Scan(&v); err != nil {
			t.Fatalf("读取 server_version 失败: %v", err)
		}
		return v
	}
	before1, before2 := versionOf(id1), versionOf(id2)

	if _, err := BatchDeleteTasksOptimized(uid, []int64{id1, id2}); err != nil {
		t.Fatalf("批量删除失败: %v", err)
	}
	if got := versionOf(id1); got != before1+1 {
		t.Errorf("批量软删应递增 server_version: %d -> %d", before1, got)
	}
	if got := versionOf(id2); got != before2+1 {
		t.Errorf("批量软删应递增 server_version: %d -> %d", before2, got)
	}
}
