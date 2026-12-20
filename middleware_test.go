package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/handlers"

	"todoapp/internal/auth"
	"todoapp/internal/db"
)

// recoveryTestLogger 适配 gorilla/handlers 的 RecoveryHandlerLogger 接口，
// 把恢复日志收集进 strings.Builder 供断言
type recoveryTestLogger struct{ b *strings.Builder }

func (l recoveryTestLogger) Println(v ...interface{}) { fmt.Fprintln(l.b, v...) }

// TestRecoveryWrapper 与 buildRouter 末端一致：panic 的 handler 被恢复为 500 而非重置连接
func TestRecoveryWrapper(t *testing.T) {
	panicker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})
	var errLog strings.Builder
	wrapped := handlers.RecoveryHandler(handlers.RecoveryLogger(recoveryTestLogger{&errLog}))(panicker)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("panic 应被恢复为 500, got %d", rec.Code)
	}
	if !strings.Contains(errLog.String(), "boom") {
		t.Errorf("recovery 日志应含 panic 信息: %q", errLog.String())
	}
}

// resetRateLimitState 清空包级限流状态，保证测试互不影响
func resetRateLimitState() {
	attemptsMutex.Lock()
	loginAttempts = make(map[string][]time.Time)
	attemptsMutex.Unlock()

	ipMutex.Lock()
	ipRequests = make(map[string][]time.Time)
	ipMutex.Unlock()
}

func setTestTrustedProxyNetworks(t *testing.T, cidrs string) {
	t.Helper()
	networks, err := parseTrustedProxyNetworks(cidrs)
	if err != nil {
		t.Fatal(err)
	}
	previous := trustedProxyNetworks
	trustedProxyNetworks = networks
	t.Cleanup(func() { trustedProxyNetworks = previous })
}

func TestRequireHTTPS(t *testing.T) {
	setTestTrustedProxyNetworks(t, "192.0.2.2/32")
	handler := requireHTTPS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		name, remote, path, proto string
		want                      int
	}{
		{"trusted", "192.0.2.2:1234", "/api/v1/health", "https", http.StatusNoContent},
		{"untrusted", "192.0.2.3:1234", "/api/v1/health", "https", http.StatusUpgradeRequired},
		{"not TLS", "192.0.2.2:1234", "/api/v1/health", "http", http.StatusUpgradeRequired},
		{"local probe", "127.0.0.1:1234", "/api/v1/ready", "", http.StatusNoContent},
		{"local business API", "127.0.0.1:1234", "/api/v1/tasks", "", http.StatusUpgradeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.RemoteAddr = tc.remote
			req.Header.Set("X-Forwarded-Proto", tc.proto)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
		})
	}
}

func TestValidateProductionConfig(t *testing.T) {
	jwt := strings.Repeat("a1b2", 16)
	kek := strings.Repeat("b2c3", 16)
	const origin = "https://todo.example.org"
	if err := validateProductionConfig(jwt, kek, origin); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ jwt, kek, origin string }{
		{"your-super-secret-jwt-key-min-32-chars-long", kek, origin},
		{jwt, jwt, origin},
		{jwt, strings.Repeat("0123456789abcdef", 4), origin},
		{jwt, strings.Repeat("0", 64), origin},
		{jwt, kek, "http://todo.example.org"},
		{jwt, kek, "https://your-domain.com"},
	} {
		if err := validateProductionConfig(tc.jwt, tc.kek, tc.origin); err == nil {
			t.Error("accepted unsafe production configuration")
		}
	}
}

func TestGetClientIPHandlesIPv6(t *testing.T) {
	setTestTrustedProxyNetworks(t, "")

	cases := map[string]string{
		"[::1]:54321":       "::1",
		"[2001:db8::1]:443": "2001:db8::1",
		"203.0.113.7:8080":  "203.0.113.7",
		"203.0.113.9":       "203.0.113.9", // 无端口时原样返回
	}
	for remote, want := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		if got := getClientIP(req); got != want {
			t.Errorf("getClientIP(%q)=%q, want %q", remote, got, want)
		}
	}
}

func TestLoginAllowedWithinWindow(t *testing.T) {
	resetRateLimitState()
	limit, _, _ := rtConfig.Values()
	ip := "1.2.3.4"
	for i := 0; i < limit; i++ {
		if !loginAllowed(ip) {
			t.Fatalf("第 %d 次失败尝试不应被限流", i+1)
		}
		recordLoginFailure(ip)
	}
	if loginAllowed(ip) {
		t.Error("超过 maxLoginAttempts 次失败后应当被限流")
	}
	// 成功登录不记录失败：不应消耗额度
	resetRateLimitState()
	for i := 0; i < limit; i++ {
		if !loginAllowed(ip) {
			t.Fatalf("仅检查不记录时第 %d 次不应被限流", i+1)
		}
	}
}

func TestLoginAllowedWindowExpiry(t *testing.T) {
	resetRateLimitState()
	_, window, _ := rtConfig.Values()
	ip := "5.6.7.8"
	// 注入窗口外的旧尝试记录
	attemptsMutex.Lock()
	loginAttempts[ip] = []time.Time{
		time.Now().Add(-2 * window),
		time.Now().Add(-2 * window),
	}
	attemptsMutex.Unlock()

	if !loginAllowed(ip) {
		t.Error("窗口外的旧记录不应导致限流")
	}
}

// 过期 IP 条目的清理由后台周期执行（pruneExpiredLoginAttempts），
// 不在每次 loginAllowed 中全表遍历
func TestLoginAllowedPrunesExpiredIPEntries(t *testing.T) {
	resetRateLimitState()
	_, window, _ := rtConfig.Values()
	expiredIP := "expired.example"
	attemptsMutex.Lock()
	loginAttempts[expiredIP] = []time.Time{time.Now().Add(-2 * window)}
	attemptsMutex.Unlock()

	pruneExpiredLoginAttempts(time.Now())

	attemptsMutex.RLock()
	_, exists := loginAttempts[expiredIP]
	attemptsMutex.RUnlock()
	if exists {
		t.Error("过期 IP 的残留条目应被清理")
	}
	resetRateLimitState()
}

func TestLoginRateLimitIsolationByIP(t *testing.T) {
	resetRateLimitState()
	limit, _, _ := rtConfig.Values()
	for i := 0; i < limit; i++ {
		recordLoginFailure("9.9.9.9")
	}
	if !loginAllowed("8.8.8.8") {
		t.Error("不同 IP 不应被连带限流")
	}
}

func TestGetClientIP(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:12345"
	if got := getClientIP(r); got != "10.0.0.1" {
		t.Errorf("RemoteAddr 回退解析错误: %q", got)
	}

	// 默认不信任 X-Forwarded-For（未配置 TRUSTED_PROXY_CIDRS）：防止客户端伪造绕过限流
	r.Header.Set("X-Forwarded-For", "203.0.113.5, 10.0.0.2")
	if got := getClientIP(r); got != "10.0.0.1" {
		t.Errorf("默认应忽略可伪造的 X-Forwarded-For: %q", got)
	}

	// 部署于可信反向代理之后（对代理配置 TRUSTED_PROXY_CIDRS）时：
	// 优先取 nginx 覆盖写入的 X-Real-IP（客户端无法伪造）
	setTestTrustedProxyNetworks(t, "10.0.0.0/24")

	r.Header.Set("X-Real-IP", "198.51.100.9")
	if got := getClientIP(r); got != "198.51.100.9" {
		t.Errorf("X-Real-IP 存在时应优先取用: %q", got)
	}
	r.Header.Del("X-Real-IP")

	// 无 X-Real-IP 时取 X-Forwarded-For 最右元素：
	// 最右一段由可信代理追加（$proxy_add_x_forwarded_for），
	// 首段是客户端可任意伪造的自报值，取首段会绕过限流与登录锁定
	if got := getClientIP(r); got != "10.0.0.2" {
		t.Errorf("X-Forwarded-For 应取最右一个 IP: %q", got)
	}

	r.Header.Set("X-Forwarded-For", "203.0.113.5")
	if got := getClientIP(r); got != "203.0.113.5" {
		t.Errorf("单段 X-Forwarded-For 应取该值: %q", got)
	}

	r.Header.Set("X-Forwarded-For", " 203.0.113.7 ")
	if got := getClientIP(r); got != "203.0.113.7" {
		t.Errorf("X-Forwarded-For 应去除空白: %q", got)
	}
}

// 伪造 XFF 首段不能改变限流判定：真实来源由最右值（代理追加）决定
func TestGetClientIPForgedXFFFirstSegment(t *testing.T) {
	setTestTrustedProxyNetworks(t, "10.0.0.0/24")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.99:1234"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8, 203.0.113.99")
	if got := getClientIP(req); got != "203.0.113.99" {
		t.Errorf("伪造首段不应被采信, got %q, want 203.0.113.99", got)
	}
}

func TestGlobalRateLimitMiddleware(t *testing.T) {
	resetRateLimitState()
	// 缩小上限便于测试
	origLimit := globalRateLimit
	globalRateLimit = 3
	defer func() { globalRateLimit = origLimit }()

	handler := globalRateLimitMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	ip := "7.7.7.7"
	var last *httptest.ResponseRecorder
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.RemoteAddr = ip + ":1000" + string(rune('0'+i))
		last = httptest.NewRecorder()
		handler.ServeHTTP(last, req)
	}
	if last.Code != http.StatusTooManyRequests {
		t.Errorf("超限后应返回 429, got %d", last.Code)
	}
	if last.Header().Get("Retry-After") != "60" {
		t.Error("429 响应应携带 Retry-After: 60")
	}
	var body map[string]string
	if err := json.Unmarshal(last.Body.Bytes(), &body); err != nil || body["error"] == "" {
		t.Errorf("429 响应体格式错误: %q", last.Body.String())
	}
}

func TestHeadersMiddleware(t *testing.T) {
	handler := headersMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	expected := map[string]string{
		"X-Content-Type-Options":    "nosniff",
		"X-Frame-Options":           "DENY",
		"Content-Security-Policy":   "default-src 'self'; img-src 'self' data:",
		"Cache-Control":             "no-store, no-cache, must-revalidate",
		"Strict-Transport-Security": "max-age=31536000; includeSubDomains",
	}
	for k, v := range expected {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("安全头 %s = %q, want %q", k, got, v)
		}
	}
	// X-XSS-Protection 已废弃且现代浏览器忽略，不再设置
	if got := rec.Header().Get("X-XSS-Protection"); got != "" {
		t.Errorf("不应再设置废弃的 X-XSS-Protection 头, got %q", got)
	}

	// 非 /api/v1/ 路径不应带 Cache-Control: no-store
	req2 := httptest.NewRequest(http.MethodGet, "/index.html", nil)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if cc := rec2.Header().Get("Cache-Control"); cc != "" {
		t.Errorf("非 API 路径不应设置 Cache-Control, got %q", cc)
	}
}

func TestSecurityMiddlewareContentType(t *testing.T) {
	handler := securityMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// POST 缺少 JSON Content-Type → 415
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader("x"))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("非 JSON Content-Type 应返回 415, got %d", rec.Code)
	}

	// POST JSON → 放行
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader("{}"))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Errorf("JSON 请求应放行, got %d", rec2.Code)
	}

	// GET 不检查 Content-Type
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Errorf("GET 不应检查 Content-Type, got %d", rec3.Code)
	}
}

func TestAuthMiddlewareRejects(t *testing.T) {
	handler := authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 无 Authorization 头
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("缺少 Authorization 应返回 401, got %d", rec.Code)
	}

	// 格式错误（非 Bearer）
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set("Authorization", "Basic abc")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Errorf("非 Bearer 格式应返回 401, got %d", rec2.Code)
	}

	// 无效 token（不触数据库即失败）
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.Header.Set("Authorization", "Bearer invalid.token.here")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Errorf("无效 token 应返回 401, got %d", rec3.Code)
	}
}

// 回归：refresh token 长效（7 天），若可当访问凭证，登出后 7 天内全部接口仍开放
func TestAuthMiddlewareRejectsRefreshToken(t *testing.T) {
	handler := authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	refreshToken, err := auth.GenerateRefreshToken("u-refresh", time.Hour)
	if err != nil {
		t.Fatalf("生成 refresh token 失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
	req.Header.Set("Authorization", "Bearer "+refreshToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("refresh token 不应作为访问凭证, 期望 401, got %d", rec.Code)
	}
}

// 回归：凭证校验的数据库查询失败必须拒绝（fail-closed），不能放行。
// 历史实现遇查询错误仅记日志后放行（fail-open），与 WebSocket 路径行为不一致，
// 登出后的 access token 在黑名单查询异常时仍可继续使用最长 15 分钟。
func TestAuthMiddlewareCredentialCheckFailClosed(t *testing.T) {
	// 用真实在册用户（token_valid_before 为 NULL）构造凭证，保证 validBefore 门通过、
	// 命中黑名单门——坏库时两个门都会 503，断言的是"查询失败不放过请求"
	if _, err := db.CreateUser("[EMAIL_7]", "TestPass@123", "user"); err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	var uid int64
	if err := db.DB.QueryRow("SELECT id FROM users WHERE email = ?", "[EMAIL_7]").Scan(&uid); err != nil {
		t.Fatalf("查询用户ID失败: %v", err)
	}

	accessToken, err := auth.GenerateAccessToken(strconv.FormatInt(uid, 10), "[EMAIL_7]", time.Hour)
	if err != nil {
		t.Fatalf("生成 access token 失败: %v", err)
	}

	// 用无效驱动地址替换全局连接，令凭证校验查询必然报错
	origDB := db.DB
	badConn, oerr := sql.Open("sqlite3", "file:/nonexistent-dir-for-failclosed-test/db?mode=ro")
	if oerr != nil {
		t.Fatalf("构造失效连接失败: %v", oerr)
	}
	db.DB = badConn
	defer func() {
		db.DB = origDB
		_ = badConn.Close()
	}()

	handler := authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("凭证校验查询失败应拒绝请求(503), got %d", rec.Code)
	}
}

func TestAdminMiddleware(t *testing.T) {
	tests := []struct {
		name string
		role string
		want int
	}{
		{"admin 放行", "admin", http.StatusOK},
		{"普通用户 403", "user", http.StatusForbidden},
		{"无角色 403", "", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := adminMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.role != "" {
				req = req.WithContext(context.WithValue(req.Context(), ctxKeyRole, tt.role))
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Errorf("role=%q 状态码 = %d, want %d", tt.role, rec.Code, tt.want)
			}
		})
	}
}

func TestContextHelpers(t *testing.T) {
	ctx := context.Background()
	if got := getUserIDFromContext(ctx); got != "" {
		t.Errorf("空上下文 userID 应为空串, got %q", got)
	}
	ctx = context.WithValue(ctx, ctxKeyUserID, "42")
	ctx = context.WithValue(ctx, ctxKeyEmail, "a@b.c")
	ctx = context.WithValue(ctx, ctxKeyRole, "admin")
	if getUserIDFromContext(ctx) != "42" || getEmailFromContext(ctx) != "a@b.c" || getRoleFromContext(ctx) != "admin" {
		t.Error("上下文取值与写入不一致")
	}
}
