package main

import (
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gorilla/handlers"
	"github.com/gorilla/mux"

	"todoapp/internal/crypto"
	"todoapp/internal/db"
	"todoapp/internal/websocket"
)

// buildRouter 装配全部路由与中间件（main 与集成测试共享）。
// 从 main() 原样抽出，行为不变。
func buildRouter(wsHub *websocket.Hub, enforceWSEncryption bool, serverPort string) http.Handler {
	// Create router with Gorilla Mux for better routing
	router := mux.NewRouter()

	// Apply security middleware
	router.Use(securityMiddleware)
	router.Use(headersMiddleware)
	router.Use(globalRateLimitMiddleware)

	// Health check endpoint (public)
	router.HandleFunc("/api/v1/health", handleHealth).Methods("GET")
	router.HandleFunc("/api/v1/ready", handleReady).Methods("GET")

	// Auth routes (public) - Registration disabled for admin-only user creation
	// router.HandleFunc("/api/v1/auth/register", handleRegister).Methods("POST")
	router.HandleFunc("/api/v1/auth/login", handleLogin).Methods("POST")
	router.HandleFunc("/api/v1/auth/refresh", handleRefresh).Methods("POST")

	// Protected routes
	protected := router.PathPrefix("/api/v1").Subrouter()
	protected.Use(authMiddleware)

	// 按 (用户, 设备) 解析该请求所属设备的密钥；找不到即 fail-closed
	resolveDeviceKey := func(r *http.Request) (*crypto.CryptoManager, error) {
		userIDStr := getUserIDFromContext(r.Context())
		deviceID := getDeviceIDFromContext(r.Context())
		if userIDStr == "" || deviceID == "" {
			return nil, errors.New("缺少用户或设备标识")
		}
		userID, err := strconv.Atoi(userIDStr)
		if err != nil {
			return nil, errors.New("无效的用户ID")
		}
		sealed, found, err := db.GetDeviceEncryptionKeySealed(userID, deviceID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errors.New("设备未配对或已撤销")
		}
		keyHex, err := crypto.OpenWithKEK(deviceKEK, sealed, deviceID)
		if err != nil {
			return nil, errors.New("设备密钥不可用")
		}
		return crypto.NewManagerFromHex(keyHex)
	}

	requireHTTPEncryption := os.Getenv("REQUIRE_HTTP_ENCRYPTION") == "true"
	em := crypto.NewEncryptionMiddleware(resolveDeviceKey, requireHTTPEncryption)
	protected.Use(em.DecryptRequest)
	protected.Use(em.EncryptResponse)

	protected.HandleFunc("/users/me", handleMe).Methods("GET")
	// 自助改密：改密成功后当前会话换取新令牌，其他设备凭旧令牌失效
	protected.HandleFunc("/users/me/password", handleChangePassword).Methods("POST")
	// logout 需要登录态（撤销当前用户的 refresh token），必须挂在受保护段
	protected.HandleFunc("/auth/logout", handleLogout).Methods("POST")
	protected.HandleFunc("/tasks", handleTasks).Methods("GET", "POST")
	// 分类管理（用户自定义分类：新增/更名/删除；删除时其下任务归"未分类"并同步）
	protected.HandleFunc("/categories", handleGetCategories).Methods("GET")
	protected.HandleFunc("/categories", handleCreateCategory).Methods("POST")
	protected.HandleFunc("/categories/{id}", handleUpdateCategory).Methods("PATCH")
	protected.HandleFunc("/categories/{id}", handleDeleteCategory).Methods("DELETE")
	// 具体路径必须注册在 {id} 之前，否则会被 {id} 捕获（如 /tasks/batch）
	protected.HandleFunc("/tasks/batch", func(w http.ResponseWriter, r *http.Request) {
		handleBatchDeleteTasks(w, r, wsHub)
	}).Methods("DELETE")
	protected.HandleFunc("/tasks/{id}", handleTaskByID).Methods("GET", "PATCH", "DELETE")
	protected.HandleFunc("/tasks/{id}/restore", handleRestoreTask).Methods("POST")
	protected.HandleFunc("/sync", func(w http.ResponseWriter, r *http.Request) { handleSync(w, r, wsHub) }).Methods("POST")
	protected.HandleFunc("/export", handleExport).Methods("GET")
	protected.HandleFunc("/import", handleImport).Methods("POST")
	protected.HandleFunc("/notifications", handleGetNotifications).Methods("GET")
	protected.HandleFunc("/notifications", handleCreateNotification).Methods("POST")
	// 具体路径必须注册在 {id} 之前，否则会被 {id} 捕获
	protected.HandleFunc("/notifications/read-all", handleMarkAllAsRead).Methods("PATCH")
	protected.HandleFunc("/notifications/unread-count", handleGetUnreadCount).Methods("GET")
	protected.HandleFunc("/notifications/clear", handleClearNotifications).Methods("DELETE")
	protected.HandleFunc("/notifications/{id}/read", handleMarkAsRead).Methods("PATCH")
	protected.HandleFunc("/notifications/{id}", handleDeleteNotification).Methods("DELETE")

	// Device pairing routes
	protected.HandleFunc("/devices/pair/init", handleInitPairing).Methods("POST")
	protected.HandleFunc("/devices/pair", handleDevicePairing).Methods("POST")
	protected.HandleFunc("/devices", handleListDevices).Methods("GET")
	protected.HandleFunc("/devices/{id}/regenerate", handleRegenerateDeviceKey).Methods("POST")
	protected.HandleFunc("/devices/{id}", func(w http.ResponseWriter, r *http.Request) {
		handleRevokeDevice(w, r, wsHub)
	}).Methods("DELETE")

	// Admin routes (requires authentication and admin role)
	admin := router.PathPrefix("/api/v1/admin").Subrouter()
	admin.Use(authMiddleware)
	admin.Use(adminMiddleware)

	admin.HandleFunc("/users", handleAdminListUsers).Methods("GET")
	admin.HandleFunc("/users", func(w http.ResponseWriter, r *http.Request) {
		email := getEmailFromContext(r.Context())
		handleAdminCreateUserWithNotification(w, r, email, wsHub)
	}).Methods("POST")
	admin.HandleFunc("/users/{id}", handleAdminUpdateUser).Methods("PATCH")
	admin.HandleFunc("/users/{id}/password", handleAdminResetPassword).Methods("POST")
	admin.HandleFunc("/users/{id}/lock", handleAdminLockUser).Methods("POST")
	admin.HandleFunc("/users/{id}/unlock", handleAdminUnlockUser).Methods("POST")
	admin.HandleFunc("/users/{id}", handleAdminDeleteUser).Methods("DELETE")

	admin.HandleFunc("/logs/login", handleAdminGetLoginLogs).Methods("GET")
	admin.HandleFunc("/logs/actions", handleAdminGetActionLogs).Methods("GET")

	admin.HandleFunc("/config", handleAdminGetConfig).Methods("GET")
	admin.HandleFunc("/config", handleAdminSetConfig).Methods("PUT")

	// T1 内网直连：Headscale AuthKey 池管理（管理员录入/查看/删除未认领条目）
	admin.HandleFunc("/tailnet/keys", handleAdminListTailnetKeys).Methods("GET")
	admin.HandleFunc("/tailnet/keys", handleAdminAddTailnetKeys).Methods("POST")
	admin.HandleFunc("/tailnet/keys/{id}", handleAdminDeleteTailnetKey).Methods("DELETE")
	admin.HandleFunc("/tailnet/keys/{id}/release", handleAdminReleaseTailnetKey).Methods("POST")

	// WebSocket endpoint（URL 零凭证：鉴权与加密协商均在首条握手消息内完成，
	// 生产环境强制加密在握手鉴权阶段执行）
	router.Handle("/ws", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handleWebSocket(w, r, wsHub, enforceWSEncryption)
	})).Methods("GET")

	// 前端静态资源与 SPA fallback：注册在所有 API 路由之后兜底。
	// 静态目录可通过 STATIC_DIR 覆盖（Docker 镜像内为 web/build）；目录不存在（如无前端的开发场景）时不启用。
	staticDir := os.Getenv("STATIC_DIR")
	if staticDir == "" {
		staticDir = "web/build"
	}
	if _, err := os.Stat(filepath.Join(staticDir, "index.html")); err == nil {
		router.PathPrefix("/").Handler(serveStaticHandler(staticDir))
	}

	// CORS handling for development
	corsHandler := handlers.CORS(
		handlers.AllowedOrigins(getAllowedOrigins(serverPort)),
		handlers.AllowedMethods([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}),
		handlers.AllowedHeaders([]string{"Content-Type", "Authorization", "X-Request-ID", "X-Device-ID", "X-Encrypted", "X-Accept-Encrypted"}),
		handlers.AllowCredentials(),
	)(router)

	// panic 恢复：handler 异常时统一返回 500 而非让客户端收到连接重置，并保留堆栈日志
	return handlers.RecoveryHandler()(corsHandler)
}

// getAllowedOrigins 读取 CORS 来源白名单。
// 优先使用 ALLOWED_ORIGINS 环境变量（逗号分隔多个来源，如 https://a.com,https://b.com）；
// 未配置时回退到本地开发默认值，保持既有行为不变。
// 显式拒绝 "*"：本服务始终允许携带凭据，通配符会放行任意来源的跨站凭据请求。
func getAllowedOrigins(serverPort string) []string {
	if raw := os.Getenv("ALLOWED_ORIGINS"); raw != "" {
		var origins []string
		for _, o := range strings.Split(raw, ",") {
			if o = strings.TrimSpace(o); o != "" && o != "*" {
				origins = append(origins, o)
			}
		}
		if len(origins) > 0 {
			return origins
		}
		log.Println("警告: ALLOWED_ORIGINS 为空或仅含通配符，已忽略并回退到本地开发默认来源")
	}
	return []string{"http://localhost:3000", "http://localhost:" + serverPort}
}

// serveStaticHandler 提供前端构建产物（web/build）的静态文件服务与 SPA fallback：
// 请求命中真实文件时直接返回；否则回退到 index.html，交由前端路由处理。
func serveStaticHandler(dir string) http.Handler {
	fs := http.Dir(dir)
	fileServer := http.FileServer(fs)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// http.Dir.Open 内置路径穿越防护（拒绝包含 .. 的路径）
		if f, err := fs.Open(r.URL.Path); err == nil {
			stat, statErr := f.Stat()
			_ = f.Close()
			if statErr == nil && !stat.IsDir() {
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		http.ServeFile(w, r, filepath.Join(dir, "index.html"))
	})
}
