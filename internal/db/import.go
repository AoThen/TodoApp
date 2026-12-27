package db

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
)

// generateImportLocalID 为导入任务生成唯一 local_id
func generateImportLocalID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("import-%d", time.Now().UnixNano())
	}
	return "import-" + hex.EncodeToString(b)
}

// BatchInsertTasks 批量插入任务（用于导入）
func BatchInsertTasks(userID int, tasks []map[string]interface{}) (insertedIDs []int64, skipped int, err error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, 0, err
	}
	committed := false
	defer func() {
		// 仅在成功提交后不再回滚。此前的 defer 读取的是被循环内 `:=` 遮蔽的 err,
		// 恒为 nil,导致出现致命错误时仍会提交并返回错误(留下部分写入)。
		if !committed {
			_ = tx.Rollback()
		}
	}()

	now := time.Now().UTC()

	for _, taskData := range tasks {
		localID := taskValue(taskData["local_id"])
		title := taskValue(taskData["title"])
		description := taskValue(taskData["description"])
		status := taskValue(taskData["status"])
		priority := taskValue(taskData["priority"])
		dueAt := taskValue(taskData["due_at"])
		recurrenceType := taskValue(taskData["recurrence_type"])
		recurrenceSeriesID := taskValue(taskData["recurrence_series_id"])

		// 导入数据可能不带 local_id，自动生成以保证幂等同步语义
		if localID == "" {
			localID = generateImportLocalID()
		}

		if title == "" {
			skipped++
			continue
		}

		if status == "" {
			status = "todo"
		}

		if priority == "" {
			priority = "medium"
		}

		// sort_order 兼容 JSON 数值与 CSV 字符串两种来源
		sortOrder := 0.0
		switch v := taskData["sort_order"].(type) {
		case float64:
			sortOrder = v
		case string:
			sortOrder, _ = strconv.ParseFloat(v, 64)
		}

		// 循环规则非法时清空，避免导入脏数据
		if recurrenceType != "" && !IsValidRecurrenceRule(recurrenceType) {
			recurrenceType = ""
			recurrenceSeriesID = ""
		}

		dueAtArg := interface{}(nil)
		if dueAt != "" {
			dueAtArg = dueAt
		}

		// 完成时间服务端推导：导入即 done 的任务记导入时间，客户端/源文件携带值忽略。
		// RFC3339 字符串存储，与 delta/REST 同步路径格式一致
		var completedAt interface{}
		if status == "done" {
			completedAt = now.Format(time.RFC3339)
		}

		// 导入分类：handler 按"分类名匹配/自动创建"解析为 ID 后透传；缺失/未识别为 0（未分类）
		var categoryID int64
		switch v := taskData["category_id"].(type) {
		case float64:
			categoryID = int64(v)
		case int64:
			categoryID = v
		case int:
			categoryID = int64(v)
		}
		if categoryID < 0 {
			categoryID = 0
		}

		importSeq, seqErr := AllocChangeSeq(tx, userID)
		if seqErr != nil {
			return nil, skipped, seqErr
		}

		result, execErr := tx.Exec(
			"INSERT INTO tasks (user_id, local_id, server_version, title, description, status, priority, due_at, is_deleted, created_at, updated_at, last_modified, completed_at, sort_order, recurrence_type, recurrence_series_id, category_id, change_seq) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			userID, localID, 1, title, description, status, priority, dueAtArg, now, now, now, completedAt, sortOrder, recurrenceType, recurrenceSeriesID, categoryID, importSeq,
		)
		if execErr != nil {
			// 单行失败(如 local_id 冲突)跳过并计数,不中断整批
			skipped++
			continue
		}

		id, idErr := result.LastInsertId()
		if idErr != nil {
			// 致命错误:回滚整批并向上抛出
			return nil, skipped, idErr
		}

		insertedIDs = append(insertedIDs, id)
	}

	if err := tx.Commit(); err != nil {
		return nil, skipped, err
	}
	committed = true
	return insertedIDs, skipped, nil
}

// taskValue 从interface安全地转换为字符串
func taskValue(v interface{}) string {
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
	case int:
		return fmt.Sprintf("%d", val)
	case bool:
		if val {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}
