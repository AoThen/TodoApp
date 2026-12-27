package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

import (
	"todoapp/internal/auth"
	"todoapp/internal/db"
	"todoapp/internal/response"
	"todoapp/internal/validator"
)

// maskEmail 日志脱敏：仅保留本地部分首字符与域名（如 a***@example.com），避免日志泄露完整邮箱
func maskEmail(email string) string {
	at := strings.Index(email, "@")
	if at <= 0 {
		return "***"
	}
	return email[:1] + "***" + email[at:]
}

// clearLegacyRefreshCookie 清理旧版本在 Path "/" 下写入的同名 refresh_token cookie：
// cookie 路径由 "/" 收窄到 /api/v1/auth 后，旧 cookie 不会被新路径的登出指令命中。
// 仅在登出时调用：登录/刷新时下发清除枚会让"取最后一枚同名 cookie"的朴素客户端拿到空值；
// 会话期内双枚共存由浏览器按路径长度排序（长路径优先）正确处理，登出即可一并清除。
func clearLegacyRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     "refresh_token",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   os.Getenv("ENVIRONMENT") == "production",
		MaxAge:   -1,
		SameSite: cookieSameSite,
	})
}

func handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
		return
	}

	// 验证输入
	if req.Email == "" || req.Password == "" {
		response.ErrorResponse(w, "邮箱和密码是必填项", http.StatusBadRequest)
		return
	}

	// 验证邮箱格式
	if !validator.IsValidEmail(req.Email) {
		response.ErrorResponse(w, "邮箱格式无效", http.StatusBadRequest)
		return
	}

	// 获取客户端 IP 并检查速率限制
	ip := getClientIP(r)
	if !loginAllowed(ip) {
		response.ErrorResponse(w, "登录尝试次数过多，请稍后再试", http.StatusTooManyRequests)
		return
	}

	// 验证用户凭据
	userID, verifiedHash, err := db.ValidateUserCredentials(req.Email, req.Password)
	if err != nil {
		log.Printf("登录失败 %s: %v", maskEmail(req.Email), err)

		// 记录失败的登录尝试（仅失败消耗 IP 限额，成功登录不计数）
		recordLoginFailure(ip)
		maxAttempts, _, lockout := rtConfig.Values()
		if err := db.RecordFailedLogin(req.Email, maxAttempts, lockout); err != nil {
			log.Printf("记录失败登录尝试错误: %v", err)
		}
		if err := db.LogLoginAttempt(req.Email, ip, false); err != nil {
			log.Printf("记录登录尝试错误: %v", err)
		}

		// 检查账户是否被锁定
		locked, lockedUntil, lockErr := db.IsAccountLocked(req.Email)
		if lockErr == nil && locked {
			response.ErrorResponse(w, fmt.Sprintf("账户已被锁定，将在 %s 后解锁", lockedUntil.Format("2006-01-02 15:04:05")), http.StatusLocked)
			return
		}

		response.ErrorResponse(w, "邮箱或密码错误", http.StatusUnauthorized)
		return
	}

	// 重置失败登录尝试
	if err := db.ResetFailedLogin(req.Email); err != nil {
		log.Printf("重置失败登录尝试错误: %v", err)
	}
	if err := db.LogLoginAttempt(req.Email, ip, true); err != nil {
		log.Printf("记录登录尝试错误: %v", err)
	}

	// 生成令牌
	accessToken, err := auth.GenerateAccessToken(userID, req.Email, accessTokenDuration)
	if err != nil {
		log.Printf("生成访问令牌失败: %v", err)
		response.ErrorResponse(w, "内部服务器错误", http.StatusInternalServerError)
		return
	}

	refreshToken, err := auth.GenerateRefreshToken(userID, refreshTokenDuration)
	if err != nil {
		log.Printf("生成刷新令牌失败: %v", err)
		response.ErrorResponse(w, "内部服务器错误", http.StatusInternalServerError)
		return
	}

	// 持久化刷新令牌
	expiresAt := time.Now().Add(refreshTokenDuration)
	saved, err := db.SaveLoginSession(r.Context(), userID, verifiedHash, refreshToken, expiresAt)
	if err != nil {
		log.Printf("保存刷新令牌失败: %v", err)
		response.ErrorResponse(w, "登录暂不可用，请稍后重试", http.StatusServiceUnavailable)
		return
	}

	if !saved {
		response.ErrorResponse(w, "账户状态已变更，请重新登录", http.StatusUnauthorized)
		return
	}

	// 在生产环境设置安全 cookie
	isSecure := os.Getenv("ENVIRONMENT") == "production"

	http.SetCookie(w, &http.Cookie{
		Name:     "refresh_token",
		Value:    refreshToken,
		// 收窄到 /api/v1/auth：刷新/登出端点均在该前缀下，避免令牌随无关请求回传
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   isSecure,
		Expires:  expiresAt,
		SameSite: cookieSameSite,
	})

	// 强制改密标记（管理员建号/重置后置位）：下发给客户端触发强制改密流程；
	// 读取失败不阻断登录，客户端可在 /users/me 再次获得
	mustChange, merr := db.MustChangePassword(userID)
	if merr != nil {
		log.Printf("读取强制改密标记失败 user_id=%s: %v", userID, merr)
		mustChange = false
	}

	response.SuccessResponse(w, map[string]interface{}{
		"access_token":       accessToken,
		"expires_in":         int(accessTokenDuration.Seconds()),
		"must_change_password": mustChange,
	}, http.StatusOK)
}

func handleRefresh(w http.ResponseWriter, r *http.Request) {
	// 从 cookie 读取刷新令牌并验证
	c, err := r.Cookie("refresh_token")
	if err != nil {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}
	claims, err := auth.ValidateToken(c.Value)
	if err != nil || claims.TokenType != "refresh" || claims.IssuedAt == nil || claims.ExpiresAt == nil {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	// Sign before taking the database write lock. If a password reset commits
	// after rotation, both newly issued credentials must predate that reset.
	newRefresh, err := auth.GenerateRefreshToken(claims.UserID, refreshTokenDuration)
	if err != nil {
		log.Printf("生成刷新令牌失败: %v", err)
		response.ErrorResponse(w, "内部服务器错误", http.StatusInternalServerError)
		return
	}
	// Refresh JWTs have no email. Read the current address for identity metadata;
	// the rotation transaction authoritatively checks the account and old token.
	var email string
	err = db.DB.QueryRowContext(r.Context(), "SELECT email FROM users WHERE id = ?", claims.UserID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}
	if err != nil {
		log.Printf("查询刷新账户失败: %v", err)
		response.ErrorResponse(w, "刷新暂不可用，请稍后重试", http.StatusServiceUnavailable)
		return
	}
	newAccess, err := auth.GenerateAccessToken(claims.UserID, email, accessTokenDuration)
	if err != nil {
		log.Printf("生成访问令牌失败: %v", err)
		response.ErrorResponse(w, "内部服务器错误", http.StatusInternalServerError)
		return
	}
	expiresAt := time.Now().Add(refreshTokenDuration)
	switch err := db.RotateRefreshToken(r.Context(), claims.UserID, c.Value, newRefresh, claims.IssuedAt.Time, expiresAt); {
	case errors.Is(err, db.ErrRefreshRejected):
		response.ErrorResponse(w, "无效的刷新令牌", http.StatusUnauthorized)
		return
	case errors.Is(err, db.ErrAccountLocked):
		response.ErrorResponse(w, "账户已被锁定", http.StatusLocked)
		return
	case err != nil:
		log.Printf("轮换刷新令牌失败: %v", err)
		response.ErrorResponse(w, "刷新暂不可用，请稍后重试", http.StatusServiceUnavailable)
		return
	}

	isSecure := os.Getenv("ENVIRONMENT") == "production"
	http.SetCookie(w, &http.Cookie{
		Name:     "refresh_token",
		Value:    newRefresh,
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   isSecure,
		Expires:  expiresAt,
		SameSite: cookieSameSite,
	})

	// 刷新是设备重新上线的自然时机：顺带下发强制改密标记
	mustChange, merr := db.MustChangePassword(claims.UserID)
	if merr != nil {
		log.Printf("读取强制改密标记失败 user_id=%s: %v", claims.UserID, merr)
		mustChange = false
	}

	response.SuccessResponse(w, map[string]interface{}{
		"access_token":       newAccess,
		"expires_in":         int(accessTokenDuration.Seconds()),
		"must_change_password": mustChange,
	}, http.StatusOK)
}

func handleLogout(w http.ResponseWriter, r *http.Request) {
	// 从上下文获取用户 ID
	userID := getUserIDFromContext(r.Context())
	if userID == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	parts := strings.SplitN(r.Header.Get("Authorization"), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}
	claims, err := auth.ValidateToken(parts[1])
	if err != nil || claims.TokenType != "access" || claims.ExpiresAt == nil || claims.UserID != userID {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}
	var refreshToken string
	if c, err := r.Cookie("refresh_token"); err == nil {
		refreshToken = c.Value
	}
	if err := db.RevokeSessionTokens(r.Context(), userID, parts[1], refreshToken, claims.ExpiresAt.Time); err != nil {
		log.Printf("撤销会话失败: %v", err)
		response.ErrorResponse(w, "登出暂不可用，请稍后重试", http.StatusServiceUnavailable)
		return
	}

	// 清除 cookie（含旧 Path "/" 下的历史同名 cookie）
	http.SetCookie(w, &http.Cookie{
		Name:     "refresh_token",
		Value:    "",
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   os.Getenv("ENVIRONMENT") == "production",
		MaxAge:   -1,
		SameSite: cookieSameSite,
	})
	clearLegacyRefreshCookie(w)

	response.SuccessResponse(w, map[string]string{"status": "已登出"}, http.StatusOK)
}

func handleMe(w http.ResponseWriter, r *http.Request) {
	userID := getUserIDFromContext(r.Context())
	if userID == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	user, err := db.GetUserByID(userID)
	if err != nil {
		if strings.Contains(err.Error(), "用户不存在") {
			response.ErrorResponse(w, "用户不存在", http.StatusNotFound)
			return
		}
		response.ErrorResponse(w, "获取用户信息失败", http.StatusInternalServerError)
		return
	}

	user["role"] = getRoleFromContext(r.Context())
	response.SuccessResponse(w, user, http.StatusOK)
}

type changePasswordReq struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// handleChangePassword 自助改密：账号级防爆破与登录失败共享 failed_attempts 计数
//（锁定经 CheckAccess 全端点生效）；成功后抬升凭证水位并签发新会话——
// 当前设备无感继续，其他设备凭旧令牌立即失效。
func handleChangePassword(w http.ResponseWriter, r *http.Request) {
	userIDStr := getUserIDFromContext(r.Context())
	if userIDStr == "" {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}
	userID, err := strconv.ParseInt(userIDStr, 10, 64)
	if err != nil {
		response.ErrorResponse(w, "未授权", http.StatusUnauthorized)
		return
	}

	var req changePasswordReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		response.ErrorResponse(w, "无效的请求体", http.StatusBadRequest)
		return
	}
	if req.OldPassword == "" || req.NewPassword == "" {
		response.ErrorResponse(w, "旧密码和新密码是必填项", http.StatusBadRequest)
		return
	}
	if err := validator.ValidatePassword(req.NewPassword); err != nil {
		response.ErrorResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	// 邮箱以库内值为准（token 携带的邮箱在管理员改邮后可能已过期）
	email, err := db.GetUserEmail(userID)
	if err != nil {
		response.ErrorResponse(w, "获取用户信息失败", http.StatusInternalServerError)
		return
	}

	locked, lockedUntil, lockErr := db.IsAccountLocked(email)
	if lockErr == nil && locked {
		response.ErrorResponse(w, fmt.Sprintf("账户已被锁定，将在 %s 后解锁", lockedUntil.Format("2006-01-02 15:04:05")), http.StatusLocked)
		return
	}

	// 旧密码校验（含哑比较对齐）；失败与登录失败共享计数器（凭据敏感操作，落审计日志）
	uid, oldHash, err := db.ValidateUserCredentials(email, req.OldPassword)
	if err != nil {
		maxAttempts, _, lockout := rtConfig.Values()
		if ferr := db.RecordFailedLogin(email, maxAttempts, lockout); ferr != nil {
			log.Printf("记录改密失败尝试错误: %v", ferr)
		}
		if lerr := db.LogLoginAttempt(email, getClientIP(r), false); lerr != nil {
			log.Printf("记录改密失败审计错误: %v", lerr)
		}
		log.Printf("用户 %s 改密旧密码校验失败", maskEmail(email))
		if locked, lockedUntil, lerr := db.IsAccountLocked(email); lerr == nil && locked {
			response.ErrorResponse(w, fmt.Sprintf("账户已被锁定，将在 %s 后解锁", lockedUntil.Format("2006-01-02 15:04:05")), http.StatusLocked)
			return
		}
		response.ErrorResponse(w, "旧密码错误", http.StatusBadRequest)
		return
	}

	newHash, err := db.ChangeOwnPassword(uid, oldHash, req.NewPassword)
	switch {
	case errors.Is(err, db.ErrSamePassword):
		response.ErrorResponse(w, "新密码不能与旧密码相同", http.StatusBadRequest)
		return
	case errors.Is(err, db.ErrPasswordStateChanged):
		response.ErrorResponse(w, "账户状态已变更，请重新登录", http.StatusUnauthorized)
		return
	case err != nil:
		log.Printf("自助改密失败 user_id=%s: %v", userIDStr, err)
		response.ErrorResponse(w, "修改密码失败", http.StatusInternalServerError)
		return
	}

	// 改密成功：重置共享失败计数
	if rerr := db.ResetFailedLogin(email); rerr != nil {
		log.Printf("重置改密失败计数错误: %v", rerr)
	}

	// 水位已在 ChangeOwnPassword 提交时抬升：此刻起签发的新令牌 iat 晚于水位，
	// 旧令牌的 CheckAccess 判定因此立即失效
	accessToken, err := auth.GenerateAccessToken(uid, email, accessTokenDuration)
	if err != nil {
		log.Printf("生成访问令牌失败: %v", err)
		response.ErrorResponse(w, "内部服务器错误", http.StatusInternalServerError)
		return
	}
	refreshToken, err := auth.GenerateRefreshToken(uid, refreshTokenDuration)
	if err != nil {
		log.Printf("生成刷新令牌失败: %v", err)
		response.ErrorResponse(w, "内部服务器错误", http.StatusInternalServerError)
		return
	}
	expiresAt := time.Now().Add(refreshTokenDuration)
	saved, err := db.SaveLoginSession(r.Context(), uid, newHash, refreshToken, expiresAt)
	if err != nil {
		log.Printf("保存新会话失败: %v", err)
		response.ErrorResponse(w, "密码修改后保存会话失败，请重新登录", http.StatusServiceUnavailable)
		return
	}
	if !saved {
		response.ErrorResponse(w, "账户状态已变更，请重新登录", http.StatusUnauthorized)
		return
	}

	isSecure := os.Getenv("ENVIRONMENT") == "production"
	http.SetCookie(w, &http.Cookie{
		Name:     "refresh_token",
		Value:    refreshToken,
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   isSecure,
		Expires:  expiresAt,
		SameSite: cookieSameSite,
	})

	log.Printf("用户 %s 完成自助改密", maskEmail(email))
	response.SuccessResponse(w, map[string]interface{}{
		"access_token":       accessToken,
		"expires_in":         int(accessTokenDuration.Seconds()),
		"must_change_password": false,
	}, http.StatusOK)
}

type task struct {
	ID          int    `json:"id,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status,omitempty"`
	Priority    string `json:"priority,omitempty"`
	DueAt       string `json:"due_at,omitempty"`
	// 指针区分"未携带"（保持默认/原值）与"显式 0"（归未分类）
	CategoryID *int64 `json:"category_id,omitempty"`
}
