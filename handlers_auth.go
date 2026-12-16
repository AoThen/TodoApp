package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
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
// cookie 路径由 "/" 收窄到 /api/v1/auth 后，旧 cookie 不会被新登出指令命中，
// 浏览器可能长期同时持有两枚（请求会双带同名 cookie）。登录/刷新/登出时顺带过期旧路径那枚。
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
	clearLegacyRefreshCookie(w)

	response.SuccessResponse(w, map[string]interface{}{
		"access_token": accessToken,
		"expires_in":   int(accessTokenDuration.Seconds()),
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
	clearLegacyRefreshCookie(w)

	response.SuccessResponse(w, map[string]interface{}{
		"access_token": newAccess,
		"expires_in":   int(accessTokenDuration.Seconds()),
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

type task struct {
	ID          int    `json:"id,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status,omitempty"`
	Priority    string `json:"priority,omitempty"`
	DueAt       string `json:"due_at,omitempty"`
}
