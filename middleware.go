package main

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

import (
	"todoapp/internal/auth"
	"todoapp/internal/db"
	"todoapp/internal/response"
)

// contextKey 自定义 context key 类型，避免使用内置 string 作为 key 产生碰撞
type contextKey string

const (
	ctxKeyUserID   contextKey = "userID"
	ctxKeyEmail    contextKey = "email"
	ctxKeyRole     contextKey = "role"
	ctxKeyDeviceID contextKey = "deviceID"
)

// loginAllowed 检查该 IP 在窗口期内是否还有登录尝试额度（只检查不记录，成功登录不消耗额度）
func loginAllowed(ip string) bool {
	attemptsMutex.Lock()
	defer attemptsMutex.Unlock()

	now := time.Now()

	// 清理旧的尝试记录
	var validAttempts []time.Time
	for _, t := range loginAttempts[ip] {
		if now.Sub(t) < loginAttemptWindow {
			validAttempts = append(validAttempts, t)
		}
	}
	loginAttempts[ip] = validAttempts

	// 清理已过期 IP 的残留条目，防止内存随源 IP 数量无限增长
	for k, attempts := range loginAttempts {
		var valid []time.Time
		for _, t := range attempts {
			if now.Sub(t) < loginAttemptWindow {
				valid = append(valid, t)
			}
		}
		if len(valid) == 0 {
			delete(loginAttempts, k)
		} else {
			loginAttempts[k] = valid
		}
	}

	return len(validAttempts) < maxLoginAttempts
}

// recordLoginFailure 记录一次失败的登录尝试（占用该 IP 的登录额度）
func recordLoginFailure(ip string) {
	attemptsMutex.Lock()
	defer attemptsMutex.Unlock()
	loginAttempts[ip] = append(loginAttempts[ip], time.Now())
}

// Global rate limiting structures
var (
	ipRequests      = make(map[string][]time.Time)
	ipMutex         sync.RWMutex
	globalRateLimit = getRateLimitFromEnv()
	rateLimitWindow = time.Minute
)

func getRateLimitFromEnv() int {
	defaultLimit := 600
	envLimit := os.Getenv("RATE_LIMIT_PER_MINUTE")
	if envLimit != "" {
		limit, err := strconv.Atoi(envLimit)
		if err != nil || limit <= 0 {
			log.Printf("RATE_LIMIT_PER_MINUTE 环境变量无效，使用默认值: %d", defaultLimit)
			return defaultLimit
		}
		log.Printf("全局限流已启用: 每分钟 %d 次请求", limit)
		return limit
	}
	log.Printf("全局限流已启用: 每分钟 %d 次请求 (默认)", defaultLimit)
	return defaultLimit
}

func cleanupIPRequests() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		ipMutex.Lock()
		now := time.Now()
		activeCount := 0

		for ip, times := range ipRequests {
			hasActive := false
			for _, t := range times {
				if now.Sub(t) < rateLimitWindow {
					hasActive = true
					break
				}
			}
			if hasActive {
				activeCount++
			} else {
				delete(ipRequests, ip)
			}
		}
		ipMutex.Unlock()

		log.Printf("IP限流清理完成，活跃IP数: %d", activeCount)
	}
}

// globalRateLimitMiddleware 全局请求限流中间件

func globalRateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := getClientIP(r)

		// 仅在限流判定期间持锁；绝不能带着锁调用 next.ServeHTTP——
		// WebSocket 等长连接 handler 会长期占用锁，阻塞整个服务的后续请求
		ipMutex.Lock()
		now := time.Now()

		// 清理过期请求记录
		var validRequests []time.Time
		for _, t := range ipRequests[ip] {
			if now.Sub(t) < rateLimitWindow {
				validRequests = append(validRequests, t)
			}
		}

		if len(validRequests) >= globalRateLimit {
			ipRequests[ip] = validRequests
			ipMutex.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "请求过于频繁，请稍后再试",
			})
			return
		}

		ipRequests[ip] = append(validRequests, now)
		ipMutex.Unlock()

		next.ServeHTTP(w, r)
	})
}

// trustedProxy 是否信任反向代理的 X-Forwarded-For 头。
// 仅当后端部署在可信反向代理（如 Nginx）之后时设为 true；直连时必须为 false，
// 否则客户端可伪造 X-Forwarded-For 绕过基于 IP 的限流与审计。
var trustedProxy = os.Getenv("TRUSTED_PROXY") == "true"

// getClientIP 获取客户端 IP 地址
func getClientIP(r *http.Request) string {
	if trustedProxy {
		forwarded := r.Header.Get("X-Forwarded-For")
		if forwarded != "" {
			ips := strings.Split(forwarded, ",")
			if len(ips) > 0 {
				return strings.TrimSpace(ips[0])
			}
		}
	}
	// RemoteAddr 形如 "ip:port";IPv6 为 "[::1]:port"。用 SplitHostPort 正确剥离端口,
	// 避免 strings.Split(...,":") 在 IPv6 下取值错误(导致所有 IPv6 客户端共用同一限流桶)
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func securityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 加密请求体为 application/octet-stream，解密后才是 JSON；此类请求跳过 Content-Type 校验
		encryptedBody := r.Header.Get("X-Encrypted") == "true"
		// Validate content type for POST/PUT/PATCH（导入接口使用 multipart 上传，需放行）
		if r.Method != "GET" && r.Method != "DELETE" && !encryptedBody {
			contentType := r.Header.Get("Content-Type")
			if !strings.Contains(contentType, "application/json") && !strings.Contains(contentType, "multipart/form-data") {
				http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
				return
			}
		}

		// Validate request size
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodySize)

		next.ServeHTTP(w, r)
	})
}

// headersMiddleware adds security headers

func headersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Security headers
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-XSS-Protection", "1; mode=block")
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		w.Header().Set("Content-Security-Policy", "default-src 'self'")

		// 请求 ID 端到端追踪：客户端携带 X-Request-ID 时原样回写，便于联调与日志关联
		if reqID := r.Header.Get("X-Request-ID"); reqID != "" {
			w.Header().Set("X-Request-ID", reqID)
		}

		// Cache control for API endpoints
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
			w.Header().Set("Pragma", "no-cache")
		}

		next.ServeHTTP(w, r)
	})
}

// authMiddleware validates JWT tokens

func authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
			http.Error(w, "invalid authorization header format", http.StatusUnauthorized)
			return
		}

		token := parts[1]
		claims, err := auth.ValidateToken(token)
		if err != nil {
			log.Printf("Token validation failed: %v", err)
			http.Error(w, "invalid or expired token", http.StatusUnauthorized)
			return
		}

		// 访问接口仅接受 access token：refresh token 长效（7 天），若放行则登出后
		// 客户端持有的 refresh token 仍可当访问凭证调用全部受保护接口
		if claims.TokenType != "access" {
			http.Error(w, "token type not allowed", http.StatusUnauthorized)
			return
		}

		// 登出即失效：命中黑名单的访问令牌直接拒绝。
		// 查询异常时放行（fail-open）并记录日志——令牌本身仍有较短有效期，避免数据库抖动导致全站不可用
		blacklisted, err := db.IsTokenBlacklisted(token)
		if err != nil {
			log.Printf("Token blacklist check failed: %v", err)
		}
		if blacklisted {
			http.Error(w, "token has been revoked", http.StatusUnauthorized)
			return
		}

		// Get user role from database
		role, err := db.GetUserRole(claims.UserID)
		if err != nil {
			log.Printf("Failed to get user role: %v", err)
			role = "user"
		}

		// Store user ID, email and role in context for handlers to use
		ctx := context.WithValue(r.Context(), ctxKeyUserID, claims.UserID)
		ctx = context.WithValue(ctx, ctxKeyEmail, claims.Email)
		ctx = context.WithValue(ctx, ctxKeyRole, role)
		if deviceID := strings.TrimSpace(r.Header.Get("X-Device-ID")); deviceID != "" {
			ctx = context.WithValue(ctx, ctxKeyDeviceID, deviceID)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// adminMiddleware checks if the user has admin role

func adminMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role, ok := r.Context().Value(ctxKeyRole).(string)
		if !ok || role != "admin" {
			log.Printf("Unauthorized admin access attempt from user with role: %v", role)
			response.ErrorResponse(w, "禁止访问：需要管理员权限", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// webSocketEncryptionMiddleware 验证WebSocket加密设置

func webSocketEncryptionMiddleware(enforceEncryption bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			encryptionEnabled := r.URL.Query().Get("encryption") == "true"

			if enforceEncryption && !encryptionEnabled {
				log.Printf("拒绝非加密WebSocket连接（生产环境强制加密）: %s", r.RemoteAddr)
				response.ErrorResponse(w, "生产环境必须启用加密WebSocket连接", http.StatusForbidden)
				return
			}

			if !encryptionEnabled {
				log.Printf("警告：WebSocket连接未加密（%s）", r.RemoteAddr)
			}

			next.ServeHTTP(w, r)
		})
	}
}

func getUserIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(ctxKeyUserID).(string); ok {
		return id
	}
	return ""
}

func getRoleFromContext(ctx context.Context) string {
	if role, ok := ctx.Value(ctxKeyRole).(string); ok {
		return role
	}
	return ""
}

func getDeviceIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(ctxKeyDeviceID).(string); ok {
		return id
	}
	return ""
}

// ---------------- handlers ----------------

type loginReq struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func getEmailFromContext(ctx context.Context) string {
	if email, ok := ctx.Value(ctxKeyEmail).(string); ok {
		return email
	}
	return ""
}
