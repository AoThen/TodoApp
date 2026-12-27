package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/gorilla/mux"

	"todoapp/internal/db"
	"todoapp/internal/response"
)

// categoryDTO 分类响应体（与 Web/Android 端约定字段）
type categoryDTO struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	Color     string  `json:"color"`
	SortOrder float64 `json:"sort_order"`
}

func toCategoryDTO(c db.Category) categoryDTO {
	return categoryDTO{ID: c.ID, Name: c.Name, Color: c.Color, SortOrder: c.SortOrder}
}

// resolveCategoryUserID 取当前用户 ID；缺失/非法与任务接口口径一致（401/400）
func resolveCategoryUserID(w http.ResponseWriter, r *http.Request) (int, bool) {
	userIDStr := getUserIDFromContext(r.Context())
	if userIDStr == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return 0, false
	}
	userID, err := strconv.Atoi(userIDStr)
	if err != nil {
		log.Printf("转换用户ID错误: %v", err)
		response.ErrorResponse(w, "用户ID无效", http.StatusUnauthorized)
		return 0, false
	}
	return userID, true
}

// handleGetCategories 当前用户全部分类（客户端启动/每轮同步前拉取刷新本地缓存）
func handleGetCategories(w http.ResponseWriter, r *http.Request) {
	userID, ok := resolveCategoryUserID(w, r)
	if !ok {
		return
	}
	list, err := db.GetCategories(db.DB, userID)
	if err != nil {
		log.Printf("获取分类失败: user_id=%d %v", userID, err)
		response.ErrorResponse(w, "获取分类失败", http.StatusInternalServerError)
		return
	}
	dtos := make([]categoryDTO, 0, len(list))
	for _, c := range list {
		dtos = append(dtos, toCategoryDTO(c))
	}
	response.SuccessResponse(w, dtos, http.StatusOK)
}

type categoryReq struct {
	Name string `json:"name"`
}

// handleCreateCategory 新增分类：名称去重、上限校验，颜色服务端自动分配
func handleCreateCategory(w http.ResponseWriter, r *http.Request) {
	userID, ok := resolveCategoryUserID(w, r)
	if !ok {
		return
	}
	var req categoryReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
		return
	}
	created, err := db.CreateCategory(userID, req.Name)
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	response.SuccessResponse(w, toCategoryDTO(created), http.StatusCreated)
}

// handleUpdateCategory 分类更名
func handleUpdateCategory(w http.ResponseWriter, r *http.Request) {
	userID, ok := resolveCategoryUserID(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的分类ID", http.StatusBadRequest)
		return
	}
	var req categoryReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
		return
	}
	renamed, err := db.RenameCategory(userID, id, req.Name)
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	response.SuccessResponse(w, toCategoryDTO(renamed), http.StatusOK)
}

// handleDeleteCategory 删除分类：其下任务统一归"未分类"并随变更序列下发其他设备
func handleDeleteCategory(w http.ResponseWriter, r *http.Request) {
	userID, ok := resolveCategoryUserID(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的分类ID", http.StatusBadRequest)
		return
	}
	reassigned, err := db.DeleteCategory(userID, id)
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	response.SuccessResponse(w, map[string]interface{}{
		"status":           "deleted",
		"tasks_reassigned": reassigned,
	}, http.StatusOK)
}

// writeCategoryError 哨兵错误 → 精确状态码：名称空/超长/触顶 400，重名 409，不存在 404
func writeCategoryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrCategoryNameEmpty), errors.Is(err, db.ErrCategoryNameTooLong), errors.Is(err, db.ErrCategoryLimit):
		response.ErrorResponse(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, db.ErrCategoryExists):
		response.ErrorResponse(w, err.Error(), http.StatusConflict)
	case errors.Is(err, db.ErrCategoryNotFound):
		response.ErrorResponse(w, err.Error(), http.StatusNotFound)
	default:
		log.Printf("分类操作失败: %v", err)
		response.ErrorResponse(w, "操作失败", http.StatusInternalServerError)
	}
}
