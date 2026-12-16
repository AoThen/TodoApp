package main

import (
	"context"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

import (
	"todoapp/internal/config"
	"todoapp/internal/db"
	"todoapp/internal/response"
	"todoapp/internal/websocket"
)

const (
	maxRequestBodySize = 10 * 1024 * 1024 // 10MB
	cookieSameSite     = http.SameSiteStrictMode
)

// 安全与令牌相关配置：支持通过环境变量覆盖（详见 README 环境变量说明）
var (
	accessTokenDuration  = config.EnvDuration("ACCESS_TOKEN_DURATION", 15*time.Minute)
	refreshTokenDuration = config.EnvDuration("REFRESH_TOKEN_DURATION", 7*24*time.Hour)
)

// Rate limiting structures
var (
	loginAttempts = make(map[string][]time.Time)
	attemptsMutex sync.RWMutex
)

// deviceKEK 服务端库内设备密钥包装密钥（仅服务端持有，绝不下发）
var deviceKEK []byte

func init() {
	// Require JWT_SECRET from environment
	if os.Getenv("JWT_SECRET") == "" {
		log.Fatal("错误: 必须设置 JWT_SECRET 环境变量")
	}

	// Validate minimum length
	secret := os.Getenv("JWT_SECRET")
	if len(secret) < 32 {
		log.Fatal("错误: JWT_SECRET 至少需要 32 个字符")
	}

	// 加载服务端库内设备密钥包装密钥（仅服务端持有，绝不下发）
	kekHex := os.Getenv("DEVICE_KEY_KEK")
	if kekHex == "" {
		log.Fatal("错误: 必须设置 DEVICE_KEY_KEK 环境变量")
	}
	kek, err := hex.DecodeString(kekHex)
	if err != nil {
		log.Fatal("错误: DEVICE_KEY_KEK 必须为合法 hex 字符串")
	}
	if len(kek) != 32 {
		log.Fatal("错误: DEVICE_KEY_KEK 必须为 32 字节 (64 字符 hex)")
	}
	deviceKEK = kek
	log.Println("设备密钥包装密钥已加载")
}

func init() {
	go cleanupIPRequests()
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	response.SuccessResponse(w, map[string]string{
		"status": "healthy",
		"time":   time.Now().Format(time.RFC3339),
	}, http.StatusOK)
}

// Readiness only succeeds when the initialized database can serve a query.
func handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	var available int
	if db.DB == nil || db.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users)").Scan(&available) != nil {
		response.ErrorResponse(w, "数据库未就绪", http.StatusServiceUnavailable)
		return
	}
	response.SuccessResponse(w, map[string]string{"status": "ready"}, http.StatusOK)
}

func main() {
	// Load environment variables
	environment := os.Getenv("ENVIRONMENT")
	if environment == "" {
		environment = "development"
		log.Println("未设置ENVIRONMENT，默认使用development模式")
	}

	var err error
	trustedProxyNetworks, err = parseTrustedProxyNetworks(os.Getenv("TRUSTED_PROXY_CIDRS"))
	if err != nil {
		log.Fatal(err)
	}
	if environment == "production" {
		if err := validateProductionConfig(os.Getenv("JWT_SECRET"), os.Getenv("DEVICE_KEY_KEK"), os.Getenv("SERVER_URL")); err != nil {
			log.Fatal(err)
		}
	}

	// WebSocket 加密强制模式配置
	enforceWSEncryption := environment == "production"
	if envVal := os.Getenv("ENFORCE_WS_ENCRYPTION"); environment != "production" && envVal != "" {
		enforceWSEncryption = envVal == "true"
	}
	log.Printf("环境: %s, WebSocket强制加密: %v", environment, enforceWSEncryption)

	// 生产环境必须配置 WebSocket Origin 白名单：缺失时浏览器客户端会被来源校验
	// 拒绝，实时通道静默失效。启动即失败，避免带病上线
	if environment == "production" && strings.TrimSpace(os.Getenv("WS_ALLOWED_ORIGINS")) == "" {
		log.Fatal("错误: 生产环境必须配置 WS_ALLOWED_ORIGINS（前端域名白名单，逗号分隔）")
	}

	// Initialize database with connection pool
	dbPath := os.Getenv("DATABASE_URL")
	if dbPath == "" {
		dbPath = "todoapp.db"
	}
	if err := db.InitDB(dbPath); err != nil {
		log.Fatalf("failed to init db: %v", err)
	}
	log.Printf("Database initialized (%s).", dbPath)

	// 应用数据库中保存的运行时配置（管理面板历史改动的持久化值优先于环境变量默认值）
	if cfg, err := db.GetSystemConfig(); err != nil {
		log.Printf("加载运行时配置失败: %v", err)
	} else {
		rtConfig.Apply(cfg)
	}

	// Initialize WebSocket Hub
	wsHub := websocket.NewHub()
	go wsHub.Run()
	log.Println("WebSocket Hub initialized.")

	// WebSocket Origin 白名单（生产环境必须配置，防止跨站 WebSocket 劫持）
	if origins := os.Getenv("WS_ALLOWED_ORIGINS"); origins != "" {
		var originList []string
		for _, o := range strings.Split(origins, ",") {
			if o = strings.TrimSpace(o); o != "" {
				originList = append(originList, o)
			}
		}
		websocket.SetAllowedOrigins(originList)
		log.Printf("WebSocket Origin 白名单已启用: %v", originList)
	}

	// Start cleanup tasks
	go startCleanupTasks()
	log.Println("Cleanup tasks started.")

	// 读取服务器端口配置（支持 SERVER_PORT 环境变量，默认 8080）
	serverPort := os.Getenv("SERVER_PORT")
	if serverPort == "" {
		serverPort = "8080"
	}
	if _, err := strconv.Atoi(serverPort); err != nil {
		log.Printf("SERVER_PORT 环境变量无效（%q），使用默认端口 8080", serverPort)
		serverPort = "8080"
	}

	// 路由与中间件装配（与集成测试共享）
	handler := buildRouter(wsHub, enforceWSEncryption, serverPort)

	if environment == "production" {
		handler = requireHTTPS(handler)
	}

	// Configure server with timeouts
	serverAddr := ":" + serverPort
	srv := &http.Server{
		Addr:         serverAddr,
		Handler:      handler,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// 优雅停机：监听 SIGINT/SIGTERM，收到信号后等待进行中的请求完成（最长 10s）再退出
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log.Printf("Starting server on %s...", serverAddr)
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server failed: %v", err)
		}
	case <-ctx.Done():
		log.Println("收到退出信号，开始优雅停机...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("优雅停机未在期限内完成: %v", err)
		}
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("server failed: %v", err)
		}
		if err := db.CloseDB(); err != nil {
			log.Printf("关闭数据库失败: %v", err)
		}
		log.Println("服务已退出")
	}
}

// In production the only plaintext hop is from an explicitly trusted TLS proxy.
func requireHTTPS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := remoteHost(r)
		localProbe := r.Method == http.MethodGet && r.URL.Path == "/api/v1/ready" &&
			(host == "127.0.0.1" || host == "::1")
		// 放行条件：本地健康探测、请求已带 TLS、或受信代理转发的 https
		secure := r.TLS != nil || (isTrustedProxy(host) && r.Header.Get("X-Forwarded-Proto") == "https")
		if !localProbe && !secure {
			http.Error(w, "请使用 HTTPS 访问", http.StatusUpgradeRequired)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func validateProductionConfig(jwtSecret, kek, serverURL string) error {
	// Production keys are independent random 32-byte values encoded as hex.
	jwtKey, jwtErr := hex.DecodeString(jwtSecret)
	if jwtErr != nil || len(jwtKey) != 32 || strings.EqualFold(jwtSecret, kek) || isExampleKey(jwtSecret) {
		return errors.New("生产 JWT_SECRET 必须是独立生成的 32 字节随机十六进制密钥")
	}
	if isExampleKey(kek) {
		return errors.New("生产 DEVICE_KEY_KEK 不得使用示例值")
	}
	u, err := url.Parse(serverURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		strings.EqualFold(u.Hostname(), "your-domain.com") {
		return errors.New("生产 SERVER_URL 必须是实际对外的 HTTPS 来源地址（不含路径、查询或凭据）")
	}
	return nil
}

func isExampleKey(key string) bool {
	return strings.EqualFold(key, strings.Repeat("0123456789abcdef", 4)) || key == strings.Repeat("0", 64)
}

func startCleanupTasks() {
	// 每小时清理一次过期通知和令牌
	ticker := time.NewTicker(1 * time.Hour)
	go func() {
		for range ticker.C {
			cleanupExpiredNotifications()
			cleanupExpiredTokens()
		}
	}()

	// 每天清理一次旧日志、删除记录与超过保留期的通知
	dailyTicker := time.NewTicker(24 * time.Hour)
	go func() {
		for range dailyTicker.C {
			if err := db.CleanupOldLoginLogs(); err != nil {
				log.Printf("Failed to cleanup old login logs: %v", err)
			}
			count, _ := db.CleanupOldDeletedTasks()
			if count > 0 {
				log.Printf("Cleaned up %d old deleted_task records", count)
			}
			retentionDays := config.EnvInt("NOTIFICATION_RETENTION_DAYS", 30)
			if n, err := db.CleanupNotificationsOlderThan(retentionDays); err != nil {
				log.Printf("Failed to cleanup notifications older than %d days: %v", retentionDays, err)
			} else if n > 0 {
				log.Printf("Cleaned up %d notifications older than %d days", n, retentionDays)
			}
			// 冲突记录与删除记录同保留期（30 天），防止 conflicts 表无限增长
			if n, err := db.CleanupOldConflicts(30); err != nil {
				log.Printf("Failed to cleanup old conflicts: %v", err)
			} else if n > 0 {
				log.Printf("Cleaned up %d old conflict records", n)
			}
		}
	}()
}

func cleanupExpiredTokens() {
	err := db.CleanupExpiredTokens()
	if err != nil {
		log.Printf("Failed to cleanup expired tokens: %v", err)
	}
}

// sendNotificationToUser 发送通知给用户（数据库 + WebSocket）
