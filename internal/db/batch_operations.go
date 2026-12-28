package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// RestoreDeletedTask 恢复删除的任务（撤销删除）
func RestoreDeletedTask(taskID int64, userID int) error {
	// 1. 查找删除记录
	var taskJSON string
	var deletedAt time.Time

	err := DB.QueryRow(
		"SELECT task_data, deleted_at FROM deleted_tasks WHERE task_id = ? AND user_id = ? AND is_restorable=1",
		taskID, userID,
	).Scan(&taskJSON, &deletedAt)

	if err != nil {
		if err == sql.ErrNoRows {
			return sql.ErrNoRows
		}
		return err
	}

	// 2. 检查30秒期限
	if time.Since(deletedAt) > 30*time.Second {
		// 标记为不可恢复
		_, _ = DB.Exec("UPDATE deleted_tasks SET is_restorable=0 WHERE task_id=? AND user_id=?", taskID, userID)
		return &UndoExpiredError{}
	}

	// 3. 解析任务数据
	var taskData map[string]interface{}
	err = json.Unmarshal([]byte(taskJSON), &taskData)
	if err != nil {
		return err
	}

	// 4. 恢复任务（递增 server_version，使其他设备能识别为一次服务端变更：
	// 否则它们用旧 client_version 同步时会命中"正常更新"分支静默覆盖，且不记冲突）
	// WHERE 限定 user_id 与 is_deleted=1：防止越权改他人任务，并保证只影响仍处于删除态的行
	// 变更序列与恢复同事务分配，成功后其他设备的增量拉取即可见本次恢复
	now := time.Now().UTC()
	title := taskJSONValue(taskData["title"])
	description := taskJSONValue(taskData["description"])
	status := taskJSONValue(taskData["status"])
	priority := taskJSONValue(taskData["priority"])
	// 截止日期同样写回：NULLIF 使空串还原为 NULL，避免撤销删除丢失删除前已有截止时间
	dueAt := taskJSONValue(taskData["due_at"])

	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	seq, err := AllocChangeSeq(tx, userID)
	if err != nil {
		return err
	}
	res, err := tx.Exec(
		"UPDATE tasks SET is_deleted=0, title=?, description=?, status=?, priority=?, due_at=NULLIF(?, ''), server_version=server_version+1, updated_at=?, last_modified=?, change_seq=? WHERE id=? AND user_id=? AND is_deleted=1",
		title, description, status, priority, dueAt, now, now, seq, taskID, userID,
	)
	if err != nil {
		return err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		// 任务不存在、已恢复或归属不符：按不存在处理，避免对不存在的数据反复恢复
		return sql.ErrNoRows
	}
	// 还原分类快照；若分类在回收站期间被其他设备删除，容错归"未分类"
	restoredCategory := taskJSONInt64(taskData["category_id"])
	if restoredCategory > 0 {
		exists, err := CategoryExistsForUser(tx, userID, restoredCategory)
		if err != nil {
			return err
		}
		if !exists {
			restoredCategory = 0
		}
	}
	if _, err := tx.Exec(
		"UPDATE tasks SET category_id=? WHERE id=? AND user_id=?",
		restoredCategory, taskID, userID,
	); err != nil {
		return err
	}

	// 5. 标记为已恢复
	if _, err = tx.Exec("UPDATE deleted_tasks SET is_restorable=0 WHERE task_id=? AND user_id=?", taskID, userID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// CleanupOldDeletedTasks 清理旧删除记录（超过30天）
func CleanupOldDeletedTasks() (int, error) {
	threshold := time.Now().AddDate(0, 0, -30).UTC()

	result, err := DB.Exec(
		"DELETE FROM deleted_tasks WHERE deleted_at < ?",
		threshold,
	)
	if err != nil {
		return 0, err
	}

	count, _ := result.RowsAffected()
	return int(count), nil
}

// taskJSONValue 从interface安全地转换为字符串
func taskJSONValue(v interface{}) string {
	if v == nil {
		return ""
	}

	switch val := v.(type) {
	case string:
		return val
	case float64:
		return fmt.Sprintf("%f", val)
	case int64:
		return fmt.Sprintf("%d", val)
	default:
		return ""
	}
}

// taskJSONInt64 从interface安全地转换为int64（JSON 数值为 float64）
func taskJSONInt64(v interface{}) int64 {
	switch val := v.(type) {
	case float64:
		return int64(val)
	case int64:
		return val
	case int:
		return int64(val)
	default:
		return 0
	}
}

// UndoExpiredError 30秒撤销期限错误
type UndoExpiredError struct{}

func (e *UndoExpiredError) Error() string {
	return "已超过30秒撤销期限"
}
