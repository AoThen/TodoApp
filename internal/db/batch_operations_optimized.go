package db

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// BatchDeleteTasksOptimized 批量软删除任务（优化版本）
func BatchDeleteTasksOptimized(userID int, taskIDs []int64) (int, error) {
	if len(taskIDs) == 0 {
		return 0, nil
	}

	tx, err := DB.Begin()
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	now := time.Now().UTC()

	// 使用 IN 子句批量获取任务数据
	placeholders := make([]string, len(taskIDs))
	args := make([]interface{}, 0, len(taskIDs)+1) // +1 for userID
	args = append(args, userID)

	for i, taskID := range taskIDs {
		placeholders[i] = "?"
		args = append(args, taskID)
	}

	query := fmt.Sprintf(
		// description/priority/due_at 允许为 NULL，用 COALESCE 归一为空串/默认值，避免 Scan 报错
		"SELECT id, COALESCE(local_id,''), server_version, title, COALESCE(description,''), status, COALESCE(priority,'medium'), COALESCE(due_at,''), COALESCE(created_at,''), COALESCE(category_id,0) FROM tasks WHERE user_id = ? AND id IN (%s) AND is_deleted = 0",
		strings.Join(placeholders, ","),
	)

	rows, err := tx.Query(query, args...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()

	// 收集需要删除的任务
	type taskData struct {
		id            int64
		localID       string
		serverVersion int
		title         string
		description   string
		status        string
		priority      string
		dueAt         string
		createdAt     string
		categoryID    int64
	}
	var tasksToProcess []taskData
	for rows.Next() {
		var t taskData
		err := rows.Scan(&t.id, &t.localID, &t.serverVersion, &t.title, &t.description, &t.status, &t.priority, &t.dueAt, &t.createdAt, &t.categoryID)
		if err != nil {
			return 0, err
		}
		tasksToProcess = append(tasksToProcess, t)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	if len(tasksToProcess) == 0 {
		return 0, nil
	}

	// 批量软删同步递增 server_version，与单条删除保持一致的跨设备版本冲突判定。
	// 逐条分配独立变更序列：多条共享同一序列会在分页拉取（change_seq > cursor）
	// 跨页边界时被跳过，导致部分删除变更永久漏下发
	for _, t := range tasksToProcess {
		seq, err := AllocChangeSeq(tx, userID)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(
			"UPDATE tasks SET is_deleted=1, server_version=server_version+1, updated_at=?, last_modified=?, change_seq=? WHERE id = ? AND user_id = ?",
			now, now, seq, t.id, userID,
		); err != nil {
			return 0, err
		}
	}

	// 批量插入删除记录（单条 SQL）
	insertPlaceholders := make([]string, len(tasksToProcess))
	insertArgs := make([]interface{}, 0, len(tasksToProcess)*4)
	for i, t := range tasksToProcess {
		insertPlaceholders[i] = "(?, ?, ?, ?)"
		taskMap := map[string]interface{}{
			"id":       t.id,
			"local_id": t.localID,
			// 软删已使任务行 server_version 自增；trash 记录"删除后版本"，与单删路径语义一致
			"server_version": t.serverVersion + 1,
			"title":          t.title,
			"description":    t.description,
			"status":         t.status,
			"priority":       t.priority,
			"due_at":         t.dueAt,
			"created_at":     t.createdAt,
			"category_id":    t.categoryID,
		}
		taskJSON, _ := json.Marshal(taskMap)
		insertArgs = append(insertArgs, t.id, userID, string(taskJSON), now)
	}

	insertQuery := fmt.Sprintf("INSERT INTO deleted_tasks (task_id, user_id, task_data, deleted_at) VALUES %s",
		strings.Join(insertPlaceholders, ","))
	_, err = tx.Exec(insertQuery, insertArgs...)
	if err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	committed = true
	return len(tasksToProcess), nil
}

// BatchDeleteTasks 批量软删除任务（使用优化版本）
func BatchDeleteTasks(userID int, taskIDs []int64) (int, error) {
	return BatchDeleteTasksOptimized(userID, taskIDs)
}
