package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

import (
	"github.com/gorilla/mux"
)

import (
	"todoapp/internal/db"
	"todoapp/internal/response"
	"todoapp/internal/types"
	"todoapp/internal/validator"
	wsclient "todoapp/internal/websocket"
)

func handleTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		// 从上下文获取用户 ID（与 POST 一致：缺失或非法直接 401，
		// 不再静默按 userID=0 查空列表返回 200）
		userIDStr := getUserIDFromContext(r.Context())
		if userIDStr == "" {
			response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
			return
		}
		userID, err := strconv.Atoi(userIDStr)
		if err != nil {
			log.Printf("转换用户ID错误: %v", err)
			response.ErrorResponse(w, "用户ID无效", http.StatusUnauthorized)
			return
		}

		// 解析分页参数
		pageStr := r.URL.Query().Get("page")
		page, err := strconv.Atoi(pageStr)
		if err != nil || page < 1 {
			page = 1
		}

		pageSizeStr := r.URL.Query().Get("page_size")
		pageSize, err := strconv.Atoi(pageSizeStr)
		if err != nil || pageSize < 1 || pageSize > 100 {
			pageSize = 20
		}

		// 解析筛选参数
		status := r.URL.Query().Get("status")
		priority := r.URL.Query().Get("priority")
		// 分类筛选：缺省/"all" = 全部；"0" = 未分类；数字 = 该分类
		category := r.URL.Query().Get("category")
		search := r.URL.Query().Get("search")
		sortBy := r.URL.Query().Get("sort_by")
		sortOrder := r.URL.Query().Get("sort_order")

		tasks, total, err := db.GetTasksFiltered(userID, page, pageSize, status, priority, category, search, sortBy, sortOrder)
		if err != nil {
			response.ErrorResponse(w, "获取任务失败", http.StatusInternalServerError)
			return
		}

		response.SuccessResponse(w, map[string]interface{}{
			"tasks": tasks,
			"pagination": map[string]interface{}{
				"page":      page,
				"page_size": pageSize,
				"total":     total,
				"pages":     (total + pageSize - 1) / pageSize,
			},
		}, http.StatusOK)
		return
	}

	// POST: 创建任务
	if r.Method == http.MethodPost {
		var t task
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
			return
		}

		if t.Title == "" {
			response.ErrorResponse(w, "标题不能为空", http.StatusBadRequest)
			return
		}
		if !validator.IsValidTaskTitle(t.Title) {
			response.ErrorResponse(w, "标题长度需在1-200字符之间", http.StatusBadRequest)
			return
		}
		if !validator.IsValidTaskDescription(t.Description) {
			response.ErrorResponse(w, "任务描述长度不能超过5000字符", http.StatusBadRequest)
			return
		}
		if t.Status != "" && !isValidTaskStatus(t.Status) {
			response.ErrorResponse(w, "任务状态无效", http.StatusBadRequest)
			return
		}
		if t.Priority != "" && !isValidTaskPriority(t.Priority) {
			response.ErrorResponse(w, "优先级无效", http.StatusBadRequest)
			return
		}
		if t.DueAt != "" {
			if _, err := time.Parse(time.RFC3339, t.DueAt); err != nil {
				if _, err2 := time.Parse("2006-01-02", t.DueAt); err2 != nil {
					response.ErrorResponse(w, "截止日期格式无效", http.StatusBadRequest)
					return
				}
			}
		}

		userIDStr := getUserIDFromContext(r.Context())
		userID := 0
		if userIDStr != "" {
			var err error
			userID, err = strconv.Atoi(userIDStr)
			if err != nil {
				response.ErrorResponse(w, "用户ID无效", http.StatusBadRequest)
				return
			}
		}

		if userID == 0 {
			response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
			return
		}

		// 分类校验（REST 严格通道）：缺省 nil = 未分类；显式携带须属于当前用户，否则 400
		categoryID := int64(0)
		if t.CategoryID != nil {
			categoryID = *t.CategoryID
			if categoryID < 0 {
				categoryID = 0
			}
			if categoryID > 0 {
				exists, cerr := db.CategoryExistsForUser(db.DB, userID, categoryID)
				if cerr != nil {
					log.Printf("校验任务分类失败: %v", cerr)
					response.ErrorResponse(w, "校验分类失败", http.StatusInternalServerError)
					return
				}
				if !exists {
					response.ErrorResponse(w, "无效的分类", http.StatusBadRequest)
					return
				}
			}
		}

		taskID, err := db.CreateTaskFull(userID, "", t.Title, t.Description, t.Status, t.Priority, t.DueAt, categoryID)
		if err != nil {
			log.Printf("创建任务失败: %v", err)
			response.ErrorResponse(w, "创建任务失败", http.StatusInternalServerError)
			return
		}

		// 返回完整任务对象，与 GET 单条保持一致
		if created, getErr := db.GetTaskByID(taskID, userID); getErr == nil {
			response.SuccessResponse(w, created, http.StatusCreated)
			return
		}

		t.ID = int(taskID)
		response.SuccessResponse(w, t, http.StatusCreated)
		return
	}

	response.ErrorResponse(w, "方法不允许", http.StatusMethodNotAllowed)
}

func handleTaskByID(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	idStr := vars["id"]

	taskID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的任务ID", http.StatusBadRequest)
		return
	}

	userIDStr := getUserIDFromContext(r.Context())
	userID := 0
	if userIDStr != "" {
		userID, err = strconv.Atoi(userIDStr)
		if err != nil {
			response.ErrorResponse(w, "用户ID无效", http.StatusBadRequest)
			return
		}
	}

	if userID == 0 {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		task, err := db.GetTaskByID(taskID, userID)
		if err != nil {
			if strings.Contains(err.Error(), "任务不存在") {
				response.ErrorResponse(w, "任务不存在", http.StatusNotFound)
				return
			}
			response.ErrorResponse(w, "获取任务失败", http.StatusInternalServerError)
			return
		}
		response.SuccessResponse(w, task, http.StatusOK)

	case http.MethodPatch:
		var updateData map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&updateData); err != nil {
			response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
			return
		}

		title, _ := updateData["title"].(string)
		status, _ := updateData["status"].(string)
		description, _ := updateData["description"].(string)
		priority, _ := updateData["priority"].(string)

		dueAtRaw, hasDueAt := updateData["due_at"]
		dueAt := ""
		if hasDueAt {
			dueAt, _ = dueAtRaw.(string)
			if dueAt != "" {
				if _, err := time.Parse(time.RFC3339, dueAt); err != nil {
					if _, err2 := time.Parse("2006-01-02", dueAt); err2 != nil {
						response.ErrorResponse(w, "截止日期格式无效", http.StatusBadRequest)
						return
					}
				}
			}
		}

		// 字段级校验：与 POST 一致，拒绝枚举越界的 status/priority 与超长标题/描述，防止脏数据入库
		if msg := validateTaskFields(title, description, status, priority, dueAt); msg != "" {
			response.ErrorResponse(w, msg, http.StatusBadRequest)
			return
		}

		// 手动排序/循环任务字段：显式携带才更新
		extra := &db.TaskExtraFields{}
		hasExtra := false
		if v, ok := updateData["sort_order"].(float64); ok {
			sortOrder := v
			extra.SortOrder = &sortOrder
			hasExtra = true
		}
		if v, ok := updateData["recurrence_type"].(string); ok {
			if v != "" && !db.IsValidRecurrenceRule(v) {
				response.ErrorResponse(w, "循环规则无效", http.StatusBadRequest)
				return
			}
			recurrenceType := v
			extra.RecurrenceType = &recurrenceType
			hasExtra = true
		}
		if v, ok := updateData["recurrence_series_id"].(string); ok {
			series := v
			extra.RecurrenceSeriesID = &series
			hasExtra = true
		}
		// 分类：显式携带才更新（0 = 归未分类）；>0 须属于当前用户（REST 严格拒绝）
		if v, ok := updateData["category_id"].(float64); ok {
			catID := int64(v)
			if catID < 0 {
				catID = 0
			}
			if catID > 0 {
				exists, cerr := db.CategoryExistsForUser(db.DB, userID, catID)
				if cerr != nil {
					log.Printf("校验任务分类失败: %v", cerr)
					response.ErrorResponse(w, "校验分类失败", http.StatusInternalServerError)
					return
				}
				if !exists {
					response.ErrorResponse(w, "无效的分类", http.StatusBadRequest)
					return
				}
			}
			categoryID := catID
			extra.Category = &categoryID
			hasExtra = true
		}

		if title == "" && status == "" && description == "" && priority == "" && !hasDueAt && !hasExtra {
			response.ErrorResponse(w, "没有要更新的字段", http.StatusBadRequest)
			return
		}

		// 记录更新前状态，用于循环任务"完成时生成下一次"的迁移判断
		oldTask, _ := db.GetTaskByID(taskID, userID)
		oldStatus := ""
		if oldTask != nil {
			oldStatus, _ = oldTask["status"].(string)
		}

		err := db.UpdateTaskFull(taskID, userID, title, description, status, priority, dueAt, hasDueAt, extra)
		if err != nil {
			if strings.Contains(err.Error(), "任务不存在") {
				response.ErrorResponse(w, "任务不存在", http.StatusNotFound)
				return
			}
			response.ErrorResponse(w, "更新任务失败", http.StatusInternalServerError)
			return
		}

		// 循环任务衍生处理：补齐系列 ID；完成时物化下一次 occurrence（失败不阻断本次更新）
		newStatus := oldStatus
		if status != "" {
			newStatus = status
		}
		if extra.RecurrenceType != nil && db.IsValidRecurrenceRule(*extra.RecurrenceType) {
			if _, sErr := db.EnsureRecurrenceSeriesID(db.DB, userID, taskID); sErr != nil {
				log.Printf("补齐循环系列 ID 失败: task_id=%d %v", taskID, sErr)
			}
		}
		if newStatus == "done" && oldStatus != "done" {
			if mErr := db.MaterializeNextIfRecurring(userID, taskID); mErr != nil {
				log.Printf("生成循环任务下一次失败: task_id=%d %v", taskID, mErr)
			}
		}

		task, _ := db.GetTaskByID(taskID, userID)
		response.SuccessResponse(w, task, http.StatusOK)

	case http.MethodDelete:
		err := db.DeleteTask(taskID, userID)
		if err != nil {
			if strings.Contains(err.Error(), "任务不存在") {
				response.ErrorResponse(w, "任务不存在", http.StatusNotFound)
				return
			}
			response.ErrorResponse(w, "删除任务失败", http.StatusInternalServerError)
			return
		}
		response.SuccessResponse(w, map[string]string{"status": "deleted"}, http.StatusOK)

	default:
		response.ErrorResponse(w, "方法不允许", http.StatusMethodNotAllowed)
	}
}

type syncReq struct {
	// 增量拉取游标：per-user 单调变更序列号（0 表示尚无基线，拉全量历史）
	LastCursor int64  `json:"last_cursor"`
	Changes    []struct {
		LocalID string                 `json:"local_id"`
		Op      string                 `json:"op"`
		Payload map[string]interface{} `json:"payload"`
		CV      int                    `json:"client_version"`
	} `json:"changes"`
}

func handleBatchDeleteTasks(w http.ResponseWriter, r *http.Request, wsHub *wsclient.Hub) {
	userIDStr := getUserIDFromContext(r.Context())
	if userIDStr == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	userID, err := strconv.Atoi(userIDStr)
	if err != nil {
		response.ErrorResponse(w, "无效的用户ID", http.StatusBadRequest)
		return
	}

	var req struct {
		TaskIDs []int64 `json:"task_ids"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请�数据", http.StatusBadRequest)
		return
	}

	if len(req.TaskIDs) == 0 {
		response.ErrorResponse(w, "未选择要删除的任务", http.StatusBadRequest)
		return
	}
	// 限制单次批量条数：无上限的超大请求会长时间占用写锁并撑起 SQL 参数
	if len(req.TaskIDs) > 500 {
		response.ErrorResponse(w, "单次最多删除500个任务", http.StatusBadRequest)
		return
	}

	// 批量软删除任务
	count, err := db.BatchDeleteTasks(userID, req.TaskIDs)
	if err != nil {
		log.Printf("批量删除失败: %v", err)
		response.ErrorResponse(w, "批量删除失败", http.StatusInternalServerError)
		return
	}

	// 发送通知
	_, _ = sendNotificationToUser(userID, "tasks_deleted", "任务已删除", fmt.Sprintf("已删除 %d 个任务，30秒内可撤销", count), "normal", wsHub)

	response.SuccessResponse(w, map[string]interface{}{
		"status":              "deleted",
		"count":               count,
		"can_undo":            true,
		"undo_window_seconds": 30,
	}, http.StatusOK)
}

// handleRestoreTask 恢复删除的任务（撤销）

func handleRestoreTask(w http.ResponseWriter, r *http.Request) {
	userIDStr := getUserIDFromContext(r.Context())
	if userIDStr == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	vars := mux.Vars(r)
	taskID, err := strconv.ParseInt(vars["id"], 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的任务ID", http.StatusBadRequest)
		return
	}

	userID, _ := strconv.Atoi(userIDStr)

	// 恢复任务
	err = db.RestoreDeletedTask(taskID, userID)
	if err != nil {
		if _, ok := err.(*db.UndoExpiredError); ok {
			response.ErrorResponse(w, "已超过30秒撤销期限", http.StatusGone)
		} else if errors.Is(err, sql.ErrNoRows) {
			response.ErrorResponse(w, "任务不存在", http.StatusNotFound)
		} else {
			response.ErrorResponse(w, "恢复失败", http.StatusInternalServerError)
		}
		return
	}

	response.SuccessResponse(w, map[string]string{
		"status": "restored",
	}, http.StatusOK)
}

// handleImport 导入任务数据（JSON 或 CSV 格式）

func intelligentMerge(serverTitle, serverDesc, serverStatus string, clientProps map[string]interface{}) (string, string, string) {
	mergedTitle := serverTitle
	mergedDesc := serverDesc
	mergedStatus := serverStatus

	// 标题：优先服务器
	if clientTitle, ok := clientProps["title"].(string); ok && clientTitle != "" {
		if clientTitle != serverTitle {
			mergedTitle = serverTitle
		} else {
			mergedTitle = clientTitle
		}
	}

	// 描述：合并两者的描述
	if clientDesc, ok := clientProps["description"].(string); ok {
		if clientDesc != serverDesc && serverDesc != "" && clientDesc != "" {
			mergedDesc = fmt.Sprintf("[服务器更新] %s\n\n[客户端更新] %s", serverDesc, clientDesc)
		} else if clientDesc != "" {
			mergedDesc = clientDesc
		}
	}

	// 状态：保留较新的状态
	if clientStatus, ok := clientProps["status"].(string); ok {
		if clientStatus != serverStatus {
			mergedStatus = types.PrioritizeStatus(clientStatus, serverStatus)
		}
	}

	return mergedTitle, mergedDesc, mergedStatus
}

// recordConflict 记录冲突到数据库

func recordConflict(localID string, serverID int64, reason string, userID int) {
	options := []types.ConflictResolution{types.ConflictKeepServer, types.ConflictKeepClient, types.ConflictMerge}
	optionsJSON, err := json.Marshal(options)
	if err != nil {
		log.Printf("序列化冲突选项错误: %v", err)
		optionsJSON = []byte("[]")
	}
	if err := db.RecordConflict(userID, localID, serverID, reason, string(optionsJSON)); err != nil {
		log.Printf("记录冲突错误: %v", err)
	}
}

func isValidTaskStatus(s string) bool {
	switch s {
	case "todo", "in_progress", "done", "archived":
		return true
	}
	return false
}

func isValidTaskPriority(s string) bool {
	switch s {
	case "low", "medium", "high":
		return true
	}
	return false
}

// validateTaskFields 校验任务写入路径（REST PATCH / delta sync / 导入）可显式携带的字段。
// 空串视为"未携带"跳过；返回非空错误消息表示校验失败
func validateTaskFields(title, description, status, priority, dueAt string) string {
	if title != "" && !validator.IsValidTaskTitle(title) {
		return "标题长度需在1-200字符之间"
	}
	if description != "" && !validator.IsValidTaskDescription(description) {
		return "任务描述长度不能超过5000字符"
	}
	if status != "" && !isValidTaskStatus(status) {
		return "任务状态无效"
	}
	if priority != "" && !isValidTaskPriority(priority) {
		return "优先级无效"
	}
	if dueAt != "" {
		if _, err := time.Parse(time.RFC3339, dueAt); err != nil {
			if _, err2 := time.Parse("2006-01-02", dueAt); err2 != nil {
				return "截止日期格式无效"
			}
		}
	}
	return ""
}
