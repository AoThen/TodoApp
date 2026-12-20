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
)

import (
	"github.com/gorilla/mux"
)

import (
	"todoapp/internal/db"
	"todoapp/internal/response"
	"todoapp/internal/validator"
	wsclient "todoapp/internal/websocket"
)

func handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	// 解析分页参数
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	// 解析过滤参数
	email := r.URL.Query().Get("email")
	role := r.URL.Query().Get("role")

	users, total, err := db.GetUsersPaginated(page, pageSize, email, role)
	if err != nil {
		log.Printf("Failed to get users: %v", err)
		response.ErrorResponse(w, "获取用户列表失败", http.StatusInternalServerError)
		return
	}

	totalPages := (total + pageSize - 1) / pageSize
	hasPrev := page > 1
	hasNext := page < totalPages

	response.SuccessResponse(w, map[string]interface{}{
		"users": users,
		"pagination": map[string]interface{}{
			"page":      page,
			"page_size": pageSize,
			"total":     total,
			"pages":     totalPages,
			"has_prev":  hasPrev,
			"has_next":  hasNext,
		},
	}, http.StatusOK)
}

// handleAdminCreateUserWithNotification 创建用户并发送通知

func handleAdminCreateUserWithNotification(w http.ResponseWriter, r *http.Request, adminEmail string, wsHub *wsclient.Hub) {
	var req adminCreateUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
		return
	}

	if req.Email == "" || req.Password == "" {
		response.ErrorResponse(w, "邮箱和密码是必填项", http.StatusBadRequest)
		return
	}

	if !validator.IsValidEmail(req.Email) {
		response.ErrorResponse(w, "邮箱格式无效", http.StatusBadRequest)
		return
	}

	if req.Role != "admin" && req.Role != "user" {
		response.ErrorResponse(w, "无效的角色", http.StatusBadRequest)
		return
	}

	if err := validator.ValidatePassword(req.Password); err != nil {
		response.ErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	userID, err := db.CreateUser(req.Email, req.Password, req.Role)
	if err != nil {
		response.ErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	adminID := getUserIDFromContext(r.Context())
	ip := getClientIP(r)
	if err := db.LogAdminAction(toInt(adminID), adminEmail, "create_user", req.Email, userID,
		fmt.Sprintf("Created user with role: %s", req.Role), ip); err != nil {
		log.Printf("记录管理操作日志错误: %v", err)
	}

	response.SuccessResponse(w, map[string]interface{}{"id": userID, "email": req.Email, "role": req.Role}, http.StatusCreated)
}

func handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	userIDStr := vars["id"]
	userID, err := strconv.ParseInt(userIDStr, 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的用户ID", http.StatusBadRequest)
		return
	}

	var req adminUpdateUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
		return
	}

	if req.Email != "" && !validator.IsValidEmail(req.Email) {
		response.ErrorResponse(w, "邮箱格式无效", http.StatusBadRequest)
		return
	}

	if req.Role != "" && req.Role != "admin" && req.Role != "user" {
		response.ErrorResponse(w, "无效的角色", http.StatusBadRequest)
		return
	}

	// 先查旧值：瞬时 DB 错误必须 500 拒绝，绝不能把空串当作旧值回退（否则会清空 email/role）
	oldEmail, err := db.GetUserEmail(userID)
	if err != nil {
		if strings.Contains(err.Error(), "用户不存在") || errors.Is(err, sql.ErrNoRows) {
			response.ErrorResponse(w, "用户不存在", http.StatusNotFound)
		} else {
			response.ErrorResponse(w, "查询用户失败", http.StatusInternalServerError)
		}
		return
	}
	oldRole, err := db.GetUserRole(strconv.FormatInt(userID, 10))
	if err != nil {
		if strings.Contains(err.Error(), "用户不存在") || errors.Is(err, sql.ErrNoRows) {
			response.ErrorResponse(w, "用户不存在", http.StatusNotFound)
		} else {
			response.ErrorResponse(w, "查询用户失败", http.StatusInternalServerError)
		}
		return
	}

	// PATCH 语义：仅更新提交的字段，空字段保持原值，避免把 email/role 覆盖为空串
	newEmail := req.Email
	if newEmail == "" {
		newEmail = oldEmail
	}
	newRole := req.Role
	if newRole == "" {
		newRole = oldRole
	}

	if err := db.UpdateUser(userID, newEmail, newRole); err != nil {
		// 最后一名管理员禁止降级：否则系统失去管理入口（与删除路径保护对称）
		if strings.Contains(err.Error(), "最后一个管理员") {
			response.ErrorResponse(w, "无法降级系统最后一个管理员，请先创建新的管理员", http.StatusBadRequest)
			return
		}
		if strings.Contains(err.Error(), "UNIQUE constraint failed: users.email") {
			response.ErrorResponse(w, "该邮箱已被使用", http.StatusBadRequest)
			return
		}
		// 底层错误（含表结构细节）只进日志，不随响应外泄
		log.Printf("更新用户失败: user_id=%d %v", userID, err)
		response.ErrorResponse(w, "更新用户失败", http.StatusInternalServerError)
		return
	}

	adminID := getUserIDFromContext(r.Context())
	adminEmail := getEmailFromContext(r.Context())
	ip := getClientIP(r)

	details := "用户信息更新"
	if req.Email != "" && oldEmail != "" && oldEmail != fmt.Sprintf("ID:%d", userID) {
		details = fmt.Sprintf("邮箱: %s -> %s", oldEmail, req.Email)
	}
	if req.Role != "" {
		if details != "用户信息更新" {
			details = fmt.Sprintf("%s, 角色: %s", details, req.Role)
		} else {
			details = fmt.Sprintf("角色: %s", req.Role)
		}
	}

	if err := db.LogAdminAction(toInt(adminID), adminEmail, "update_user", req.Email, userID, details, ip); err != nil {
		log.Printf("记录管理操作日志错误: %v", err)
	}

	log.Printf("Admin %s updated user ID %d", adminEmail, userID)
	response.SuccessResponse(w, map[string]string{"status": "updated"}, http.StatusOK)
}

func handleAdminResetPassword(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	userIDStr := vars["id"]
	userID, err := strconv.ParseInt(userIDStr, 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的用户ID", http.StatusBadRequest)
		return
	}

	var req adminResetPasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
		return
	}

	if req.NewPassword == "" {
		response.ErrorResponse(w, "新密码不能为空", http.StatusBadRequest)
		return
	}
	if err := validator.ValidatePassword(req.NewPassword); err != nil {
		response.ErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := db.ResetUserPassword(userID, req.NewPassword); err != nil {
		response.ErrorResponse(w, "重置密码失败", http.StatusInternalServerError)
		return
	}

	targetEmail, _ := db.GetUserEmail(userID)
	adminID := getUserIDFromContext(r.Context())
	adminEmail := getEmailFromContext(r.Context())
	ip := getClientIP(r)
	if err := db.LogAdminAction(toInt(adminID), adminEmail, "reset_password", targetEmail, userID, "Password reset by admin", ip); err != nil {
		log.Printf("记录管理操作日志错误: %v", err)
	}

	log.Printf("Admin %s reset password for user %s (ID: %d)", adminEmail, targetEmail, userID)
	response.SuccessResponse(w, map[string]string{"status": "password reset"}, http.StatusOK)
}

func handleAdminLockUser(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	userIDStr := vars["id"]
	userID, err := strconv.ParseInt(userIDStr, 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的用户ID", http.StatusBadRequest)
		return
	}

	// 自我保护：锁当前管理员账户会导致管理面板无人可用
	if toInt(getUserIDFromContext(r.Context())) == int(userID) {
		response.ErrorResponse(w, "无法锁定当前管理员账户", http.StatusBadRequest)
		return
	}
	// 最后一名（未锁定的）管理员被锁定时无其他管理员可执行解锁，禁止；
	// 角色/计数查询失败时 fail-closed 返回 500，绝不因瞬时 DB 错误跳过保护继续锁定
	if role, roleErr := db.GetUserRole(userIDStr); roleErr != nil {
		log.Printf("锁定用户前检查角色失败 user_id=%d: %v", userID, roleErr)
		response.ErrorResponse(w, "检查用户角色失败", http.StatusInternalServerError)
		return
	} else if role == "admin" {
		adminCount, countErr := db.CountAdmins()
		if countErr != nil {
			log.Printf("锁定用户前统计管理员数失败: %v", countErr)
			response.ErrorResponse(w, "检查管理员数量失败", http.StatusInternalServerError)
			return
		}
		if adminCount <= 1 {
			response.ErrorResponse(w, "无法锁定系统最后一个管理员", http.StatusBadRequest)
			return
		}
	}

	var req adminLockUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		req.DurationMinutes = 30
	}

	if req.DurationMinutes <= 0 {
		req.DurationMinutes = 30
	}

	if err := db.LockUserAccount(userID, req.DurationMinutes); err != nil {
		response.ErrorResponse(w, "锁定账户失败", http.StatusInternalServerError)
		return
	}

	targetEmail, err := db.GetUserEmail(userID)
	if err != nil {
		log.Printf("获取用户邮箱错误: %v", err)
		targetEmail = fmt.Sprintf("ID:%d", userID)
	}
	adminID := getUserIDFromContext(r.Context())
	adminEmail := getEmailFromContext(r.Context())
	ip := getClientIP(r)
	if err := db.LogAdminAction(toInt(adminID), adminEmail, "lock_user", targetEmail, userID,
		fmt.Sprintf("Locked for %d minutes", req.DurationMinutes), ip); err != nil {
		log.Printf("记录管理操作日志错误: %v", err)
	}

	response.SuccessResponse(w, map[string]string{"status": "user locked"}, http.StatusOK)
}

func handleAdminUnlockUser(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	userIDStr := vars["id"]
	userID, err := strconv.ParseInt(userIDStr, 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的用户ID", http.StatusBadRequest)
		return
	}

	if err := db.UnlockUserAccount(userID); err != nil {
		response.ErrorResponse(w, "解锁账户失败", http.StatusInternalServerError)
		return
	}

	targetEmail, err := db.GetUserEmail(userID)
	if err != nil {
		log.Printf("获取用户邮箱错误: %v", err)
		targetEmail = fmt.Sprintf("ID:%d", userID)
	}
	adminID := getUserIDFromContext(r.Context())
	adminEmail := getEmailFromContext(r.Context())
	ip := getClientIP(r)
	if err := db.LogAdminAction(toInt(adminID), adminEmail, "unlock_user", targetEmail, userID, "Account unlocked by admin", ip); err != nil {
		log.Printf("记录管理操作日志错误: %v", err)
	}

	response.SuccessResponse(w, map[string]string{"status": "user unlocked"}, http.StatusOK)
}

func handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	userIDStr := vars["id"]
	userID, err := strconv.ParseInt(userIDStr, 10, 64)
	if err != nil {
		response.ErrorResponse(w, "无效的用户ID", http.StatusBadRequest)
		return
	}

	targetEmail, _ := db.GetUserEmail(userID)
	if err := db.DeleteUser(userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			response.ErrorResponse(w, "用户不存在", http.StatusNotFound)
			return
		}
		response.ErrorResponse(w, "删除用户失败", http.StatusBadRequest)
		return
	}

	adminID := getUserIDFromContext(r.Context())
	adminEmail := getEmailFromContext(r.Context())
	ip := getClientIP(r)
	if err := db.LogAdminAction(toInt(adminID), adminEmail, "delete_user", targetEmail, userID, "User deleted by admin", ip); err != nil {
		log.Printf("记录管理操作日志错误: %v", err)
	}

	log.Printf("Admin %s deleted user %s (ID: %d)", adminEmail, targetEmail, userID)
	response.SuccessResponse(w, map[string]string{"status": "user deleted"}, http.StatusOK)
}

func handleAdminGetLoginLogs(w http.ResponseWriter, r *http.Request) {
	filters := map[string]string{
		"email":      r.URL.Query().Get("email"),
		"success":    r.URL.Query().Get("success"),
		"start_time": r.URL.Query().Get("start_time"),
		"end_time":   r.URL.Query().Get("end_time"),
		"page":       r.URL.Query().Get("page"),
		"page_size":  r.URL.Query().Get("page_size"),
	}

	logs, err := db.GetLoginLogsWithFilters(filters)
	if err != nil {
		log.Printf("Failed to get login logs: %v", err)
		response.ErrorResponse(w, "获取登录日志失败", http.StatusInternalServerError)
		return
	}
	response.SuccessResponse(w, logs, http.StatusOK)
}

func handleAdminGetActionLogs(w http.ResponseWriter, r *http.Request) {
	filters := map[string]string{
		"email":        r.URL.Query().Get("email"),
		"target_email": r.URL.Query().Get("target_email"),
		"action":       r.URL.Query().Get("action"),
		"start_time":   r.URL.Query().Get("start_time"),
		"end_time":     r.URL.Query().Get("end_time"),
		"page":         r.URL.Query().Get("page"),
		"page_size":    r.URL.Query().Get("page_size"),
	}

	logs, err := db.GetAdminLogs(filters)
	if err != nil {
		log.Printf("Failed to get admin logs: %v", err)
		response.ErrorResponse(w, "获取操作日志失败", http.StatusInternalServerError)
		return
	}
	response.SuccessResponse(w, logs, http.StatusOK)
}

func handleAdminGetConfig(w http.ResponseWriter, r *http.Request) {
	config, err := db.GetSystemConfig()
	if err != nil {
		response.ErrorResponse(w, "获取配置失败", http.StatusInternalServerError)
		return
	}
	response.SuccessResponse(w, config, http.StatusOK)
}

// editableConfigKeys 支持运行期热更新的配置键白名单（与 runtimeConfig.Apply 一致）：
// 仅登录防护三键。其余键写库不生效，接受它们会在管理面板制造"可配置假象"，
// 故直接拒绝而不是静默落库
var editableConfigKeys = map[string]bool{
	"max_login_attempts":           true,
	"login_attempt_window_minutes": true,
	"lockout_duration_minutes":     true,
}

func handleAdminSetConfig(w http.ResponseWriter, r *http.Request) {
	var req adminConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
		return
	}

	// 统一使用去空格后的值：校验、落库、热更新三处保持一致
	value := strings.TrimSpace(req.Value)
	if req.Key == "" || value == "" {
		response.ErrorResponse(w, "配置键和值不能为空", http.StatusBadRequest)
		return
	}
	if !editableConfigKeys[req.Key] {
		response.ErrorResponse(w, "不支持的配置键（仅支持 max_login_attempts / login_attempt_window_minutes / lockout_duration_minutes）", http.StatusBadRequest)
		return
	}
	// 上限 525600（一年分钟数）：防超大值在 time.Duration(n)*time.Minute 处溢出为负
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 || n > 525600 {
		response.ErrorResponse(w, "配置值必须为 1-525600 之间的正整数", http.StatusBadRequest)
		return
	}

	adminID := getUserIDFromContext(r.Context())
	if err := db.SetSystemConfig(req.Key, value, req.Description, adminID); err != nil {
		response.ErrorResponse(w, "设置配置失败", http.StatusInternalServerError)
		return
	}
	// 登录防护类配置即时生效：写库成功后同步热更新进程内运行值（单实例部署前提）
	rtConfig.Apply(map[string]string{req.Key: value})

	adminEmail := getEmailFromContext(r.Context())
	ip := getClientIP(r)
	if err := db.LogAdminAction(toInt(adminID), adminEmail, "update_config", "", 0, fmt.Sprintf("Updated config: %s = %s", req.Key, req.Value), ip); err != nil {
		log.Printf("记录管理操作日志错误: %v", err)
	}

	response.SuccessResponse(w, map[string]string{"status": "config updated"}, http.StatusOK)
}

// Helper functions
