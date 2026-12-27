# TodoApp - 跨平台待办事项管理系统

TodoApp 是一个功能强大的跨平台任务管理应用，支持离线优先架构和实时同步。包含 Go 后端、React/TypeScript Web 前端和 Kotlin Android 原生应用。

## 核心特性

### 📋 任务管理
- 完整的任务 CRUD 操作
- 任务状态：待办 (todo)、进行中 (in_progress)、已完成 (done)、已归档 (archived)
- 优先级设置：低 (low)、中 (medium)、高 (high)
- 任务描述和截止时间支持

### 🔄 离线同步
- Delta 同步机制，实现无冲突离线/在线切换
- IndexedDB (Web) / Room (Android) 本地存储
- 自动同步后台任务
- 冲突检测与解决

### 🔐 安全认证
- JWT 访问令牌 + 刷新令牌机制
- 登录速率限制（15 分钟最多 5 次）
- 账户锁定机制（5 次失败锁定 30 分钟）
- bcrypt 密码哈希
- 完整的登录审计日志

### 🔔 实时通知
- WebSocket 实时推送
- 通知优先级：紧急、高、普通、低
- 已读/未读状态管理
- 批量标记已读
- 通知清理功能

### 📱 设备配对
- QR 码扫描配对新设备
- 服务器生成配对密钥（密钥不暴露在二维码中）
- AES-256-GCM 端到端加密
- 多设备数据同步
- 配对密钥管理（自动获取，无需手动输入）

### 👨‍💼 管理员面板
- 用户管理（创建、编辑、删除、锁定/解锁）
- 系统日志查看（登录日志、操作日志）
- 系统配置管理
- 数据导出（JSON/CSV）

## 平台功能

### Web 前端 (React/TypeScript)
- 响应式任务列表界面
- 在线状态实时显示
- 通知中心与未读计数
- 管理员面板（仅管理员可见）
- 设备配对 QR 码生成

### Android 原生应用 (Kotlin)
- Room 数据库持久化存储
- WorkManager 后台同步
- Jetpack UI 现代化界面
- 本地系统通知
- QR 码扫描器
- 登录/任务/配对/设置界面

## 快速开始

### 环境要求
- Go 1.26.12+
- Node.js 22+
- Android Studio (Android 开发)
- GCC (SQLite 需要)

### 1. 克隆项目
```bash
git clone https://github.com/yourusername/todoapp.git
cd todoapp
```

### 2. 设置环境变量
```bash
cp .env.example .env
# 编辑 .env 文件，配置以下必需的环境变量：
#
# JWT_SECRET - JWT 签名密钥 (至少32字符)
export JWT_SECRET="$(openssl rand -hex 32)"
#
# DEVICE_KEY_KEK - 设备密钥库内包装密钥 (32字节hex，仅服务端持有)
export DEVICE_KEY_KEK="$(openssl rand -hex 32)"
#
# INITIAL_ADMIN_EMAIL - 初始管理员邮箱 (首次启动必需)
export INITIAL_ADMIN_EMAIL="admin@example.com"
#
# INITIAL_ADMIN_PASSWORD - 初始管理员密码 (首次启动必需，至少16字节且需通过强度校验)
export INITIAL_ADMIN_PASSWORD="$(openssl rand -base64 32)!aA1"
```

> 注意：`.env.example` 默认为生产配置（`ENVIRONMENT=production`）。本地开发用 `go run main.go` 不会自动读取 `.env`，无需额外设置；若使用 Docker（会自动加载 `.env`），开发时需将 `.env` 中的 `ENVIRONMENT` 改为 `development`，或配置 `WS_ALLOWED_ORIGINS`（生产模式下留空会拒绝启动）。

### 3. 启动后端
```bash
CGO_ENABLED=1 go run main.go
# 后端将在 http://localhost:8080 启动
```

### 4. 启动 Web 前端
```bash
cd web
npm ci
npm run dev
# 前端将在 http://localhost:3000 启动
```

### 5. 构建 Android 应用
```bash
cd android
./gradlew assembleDebug
# APK 将生成在 android/build/outputs/apk/debug/
```

更多详细部署信息请参考 [DEPLOYMENT.md](DEPLOYMENT.md)。

## API 端点

所有端点位于 `/api/v1/` 前缀下。

### 认证
| 方法 | 端点 | 描述 | 认证 |
|------|------|------|------|
| POST | `/api/v1/auth/login` | 用户登录 | 否 |
| POST | `/api/v1/auth/refresh` | 刷新令牌 | Cookie |
| POST | `/api/v1/auth/logout` | 用户登出 | Bearer |

### 任务
| 方法 | 端点 | 描述 | 认证 |
|------|------|------|------|
| GET | `/api/v1/tasks` | 获取任务列表（支持分页、筛选、排序） | 是 |
| POST | `/api/v1/tasks` | 创建新任务 | 是 |
| GET | `/api/v1/tasks/{id}` | 获取单个任务 | 是 |
| PATCH | `/api/v1/tasks/{id}` | 更新任务 | 是 |
| DELETE | `/api/v1/tasks/{id}` | 删除任务（支持30秒内撤销） | 是 |
| POST | `/api/v1/tasks/{id}/restore` | 恢复已删除任务 | 是 |
| DELETE | `/api/v1/tasks/batch` | 批量删除任务 | 是 |

### 同步
| 方法 | 端点 | 描述 | 认证 |
|------|------|------|------|
| POST | `/api/v1/sync` | Delta 同步 | 是 |
| WS | `/ws` | WebSocket 连接 | 是 |

### 通知
| 方法 | 端点 | 描述 | 认证 |
|------|------|------|------|
| GET | `/api/v1/notifications` | 获取通知列表 | 是 |
| POST | `/api/v1/notifications` | 创建通知 | 是 |
| PATCH | `/api/v1/notifications/{id}/read` | 标记为已读 | 是 |
| PATCH | `/api/v1/notifications/read-all` | 全部标记已读 | 是 |
| DELETE | `/api/v1/notifications/{id}` | 删除通知 | 是 |
| DELETE | `/api/v1/notifications/clear` | 清理旧通知 | 是 |
| GET | `/api/v1/notifications/unread-count` | 获取未读数量 | 是 |

### 管理员（需要管理员权限）
| 方法 | 端点 | 描述 | 认证 |
|------|------|------|------|
| GET | `/api/v1/admin/users` | 获取用户列表 | 管理员 |
| POST | `/api/v1/admin/users` | 创建用户 | 管理员 |
| PATCH | `/api/v1/admin/users/{id}` | 更新用户信息 | 管理员 |
| DELETE | `/api/v1/admin/users/{id}` | 删除用户 | 管理员 |
| POST | `/api/v1/admin/users/{id}/password` | 重置用户密码 | 管理员 |
| POST | `/api/v1/admin/users/{id}/lock` | 锁定用户 | 管理员 |
| POST | `/api/v1/admin/users/{id}/unlock` | 解锁用户 | 管理员 |
| GET | `/api/v1/admin/logs/login` | 获取登录日志 | 管理员 |
| GET | `/api/v1/admin/logs/actions` | 获取操作日志 | 管理员 |
| GET | `/api/v1/admin/config` | 获取系统配置 | 管理员 |
| PUT | `/api/v1/admin/config` | 更新系统配置 | 管理员 |

### 设备管理
| 方法 | 端点 | 描述 | 认证 |
|------|------|------|------|
| GET | `/api/v1/devices` | 获取已配对设备列表 | 是 |
| POST | `/api/v1/devices/pair/init` | 初始化配对会话 | 是 |
| POST | `/api/v1/devices/pair` | 配对新设备 | 是 |
| POST | `/api/v1/devices/{id}/regenerate` | 重新生成配对密钥 | 是 |
| DELETE | `/api/v1/devices/{id}` | 撤销设备 | 是 |

### 用户
| 方法 | 端点 | 描述 | 认证 |
|------|------|------|------|
| GET | `/api/v1/users/me` | 获取当前用户信息 | 是 |

> 注：系统采用管理员建号模式（`POST /api/v1/admin/users`），不开放自助注册端点。

### 其他
| 方法 | 端点 | 描述 | 认证 |
|------|------|------|------|
| GET | `/api/v1/export` | 导出数据 (JSON/CSV) | 是 |
| POST | `/api/v1/import` | 导入数据 (JSON/CSV) | 是 |
| GET | `/api/v1/health` | 健康检查 | 否 |

## 项目结构

```
todoapp/
├── main.go                          # Go 后端入口
├── internal/
│   ├── auth/                        # JWT 认证
│   ├── config/                      # 环境变量解析
│   ├── db/                          # 数据库操作
│   ├── response/                    # 统一响应格式
│   ├── types/                       # 类型与常量
│   ├── validator/                   # 输入验证
│   ├── utils/                       # 工具（CSV 流式导出等）
│   ├── crypto/                      # 加密模块
│   └── websocket/                   # WebSocket 服务
├── prototype/                       # UI 视觉原型（零依赖单文件 HTML）
├── web/
│   └── src/
│       ├── App.tsx                  # 主组件
│       ├── components/
│       │   ├── admin/               # 管理员面板
│       │   ├── notifications/       # 通知组件
│       │   └── DevicePairing.tsx    # 设备配对
│       ├── services/
│       │   ├── api.ts               # API 客户端
│       │   ├── indexedDB.ts         # 离线存储
│       │   ├── syncManager.ts       # 同步管理
│       │   ├── notification.ts      # 通知服务
│       │   ├── websocket.ts         # WebSocket 客户端
│       │   └── admin.ts             # 管理员 API
│       └── utils/
│           ├── debounce.ts          # 防抖工具
│           └── crypto.ts            # 加密工具
├── android/
│   └── src/main/java/com/todoapp/
│       ├── config/                  # 应用配置
│       ├── data/
│       │   ├── local/               # Room 数据库
│       │   ├── remote/              # Retrofit 网络层
│       │   ├── repository/          # 仓库层
│       │   ├── sync/                # WorkManager 同步
│       │   ├── crypto/              # 加密实现
│       │   └── notify/              # 通知管理
│       └── ui/                      # UI 界面
├── .env.example                     # 环境变量模板
├── AGENTS.md                        # 开发者指南
├── DEPLOYMENT.md                    # 部署指南
└── README.md                        # 项目说明
```

## 技术栈

### 后端
- Go 1.26.12+
- SQLite3 (WAL 模式)
- Gorilla Mux (路由)
- golang-jwt (JWT 认证)
- bcrypt (密码哈希)
- Gorilla WebSocket

### 前端
- React 18
- TypeScript
- Axios
- IndexedDB (idb)
- qrcode.react (QR 码生成)
- react-toastify (Toast 通知)

### Android
- Kotlin
- ViewBinding
- Room (本地数据库)
- WorkManager (后台任务)
- Retrofit (网络请求)
- OkHttp (HTTP 客户端)
- MLKit Barcode Scanning (QR 扫描)

## 安全特性

- ✅ JWT 访问令牌（15分钟）+ 刷新令牌（7天）
- ✅ 速率限制（15分钟窗口内最多5次尝试）
- ✅ 账户锁定机制（5次失败锁定30分钟）
- ✅ bcrypt 密码哈希（cost 12）
- ✅ AES-256-GCM 客户端与服务端之间的应用层加密（服务端可解密，不替代 HTTPS）
- ✅ WebSocket 加密连接
- ✅ 完整的登录审计日志
- ✅ 输入验证和 SQL 注入防护
- ✅ 安全响应头（XSS Protection, HSTS, CSP）
- ✅ SameSite HttpOnly Cookie

**加密覆盖边界（重要）：**
- 应用层加密（AES-256-GCM，服务端可解密）仅覆盖 `/sync` 与非 GET 的 `/tasks` 及其响应（Web/Android/服务端三端 `ShouldEncrypt` 一致）；登录、导入/导出、设备配对、管理员建号与通知写操作走明文，**依赖传输层保护（HTTPS 或 Tailnet 通道加密）**。
- 配对响应下发的设备密钥与 Tailnet 凭据同样依赖传输层；在局域网明文部署（http 直连）时，这些内容可被局域网嗅探，属本项目的已知边界——无 TLS 的局域网部署仅作开发/调试用途。
- Android 对手动输入的公网 http 地址弹窗强警告（不阻断）；私网/CGNAT/Tailnet 段（100.64.0.0/10、ULA fd7a:115c:a1e0::/48）直接放行。二维码配对按管理员生成放行，不弹窗。
  (`network_security_config.xml` 保持全局明文放行：Tailnet 流量经本地代理转发，平台按目标 URL 主机判定，域名白名单无法豁免 IP 段，故拦截只能做在应用层校验。）

**安全环境变量：**
- `JWT_SECRET` - JWT 签名密钥（必需，最少32字符）
- `DEVICE_KEY_KEK` - 设备密钥的库内包装密钥（32字节hex，仅服务端持有，绝不下发）
- `INITIAL_ADMIN_EMAIL/PASSWORD` - 首次启动必需的管理员账户（无默认值，必须显式提供强密码）
- `RATE_LIMIT_PER_MINUTE` - 每IP每分钟请求限流（默认600）
- `TRUSTED_PROXY_CIDRS` - 可信 TLS 代理的 CIDR 列表（建议只配置代理本身的 `/32` 或 `/128`；Compose 自动配置）
- `WS_ALLOWED_ORIGINS` - WebSocket Origin 白名单（逗号分隔；生产环境必须配置以防跨站 WebSocket 劫持，留空将拒绝启动）
- `ALLOWED_ORIGINS` - HTTP API 的 CORS 来源白名单（逗号分隔，如 https://todo.example.com,https://www.todo.example.com；留空时仅允许 localhost 开发来源）
- `STATIC_DIR` - 前端静态资源目录（默认 web/build；后端直接提供 SPA 服务与 fallback）

## 生产部署检查清单

上线前逐项确认，避免配置疏漏导致安全加固静默失效或实时通道不可用：

- [ ] `ENVIRONMENT=production`：非 production 会关闭 WebSocket 加密强制与来源白名单校验
- [ ] `ENFORCE_WS_ENCRYPTION=true`：生产强制加密 WebSocket 连接
- [ ] `WS_ALLOWED_ORIGINS` 配置为前端实际域名（逗号分隔）：production 下留空将拒绝启动
- [ ] `ALLOWED_ORIGINS` 按部署方式配置：前端与后端同源时可留空；分离部署必须配置实际域名
- [ ] `TRUSTED_PROXY_CIDRS` 只包含 TLS 代理的地址，且代理覆盖转发头
- [ ] `SERVER_URL` 为实际的对外 HTTPS 来源地址；`make deploy` 发布 Nginx 的 `443`（TLS）与 `80`（仅 301 跳转），不发布 Go 的 `8080`
- [ ] 分别运行 `openssl rand -hex 32` 生成 `JWT_SECRET` 和 `DEVICE_KEY_KEK`，不要复用或使用占位值
- [ ] `INITIAL_ADMIN_PASSWORD` 使用强随机密码，部署后及时修改

## 开发命令

### 后端 (Go)
```bash
go run main.go                              # 开发服务器
CGO_ENABLED=1 go build -tags sqlite_fts5 -o todoapp-server .  # 生产构建
JWT_SECRET=test-secret-key-for-unit-tests-1234567890 DEVICE_KEY_KEK=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef go test ./...                                # 运行测试（需 JWT_SECRET / DEVICE_KEY_KEK）
JWT_SECRET=test-secret-key-for-unit-tests-1234567890 DEVICE_KEY_KEK=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef go test -v ./internal/db -run TestInitDB    # 运行单个测试
```

### 前端 (React/TypeScript)
```bash
cd web
npm ci && npm run dev                       # 开发服务器（Vite）
npm run build                               # 生产构建
npm test                                    # Vitest 单元/组件测试
```

### Android (Kotlin)
```bash
cd android
./gradlew assembleDebug                     # Debug APK
./gradlew assembleRelease                   # Release APK
./gradlew test                              # 单元测试（JUnit + Robolectric）
./gradlew testDebugUnitTest                 # 单元测试（Debug 变体）
./gradlew connectedAndroidTest              # 集成测试（需本地 KVM 模拟器环境）
```

### Docker
```bash
make build                                  # 构建镜像
make run                                    # 启动容器
make test                                   # 运行测试
make logs                                   # 查看日志
make clean                                  # 清理
```

## 数据库

TodoApp 使用 SQLite WAL 模式，具有以下表：

### 核心表
| 表名 | 描述 | 关键字段 |
|------|------|----------|
| `users` | 用户账户 | email, password_hash, role, is_locked |
| `tasks` | 任务数据 | user_id, local_id, server_version, status, priority |
| `notifications` | 通知 | user_id, type, priority, is_read |
| `devices` | 已配对设备 | user_id, device_id, device_type, pairing_key |

### 同步与日志
| 表名 | 描述 | 关键字段 |
|------|------|----------|
| `delta_queue` | 离线更改队列 | user_id, local_id, op, payload |
| `sync_meta` | 每用户同步游标 | user_id, last_change_seq（增量游标；last_sync_at/last_server_version 为历史列） |
| `conflicts` | 同步冲突 | local_id, server_id, reason, resolved |
| `tokens` | 刷新令牌 | user_id, token_hash, expires_at |
| `login_logs` | 登录日志 | user_id, ip, success, attempt_count |
| `admin_logs` | 管理操作日志 | admin_id, action, details |

### 系统配置
| 表名 | 描述 | 关键字段 |
|------|------|----------|
| `system_config` | 系统配置 | key, value, description |
| `deleted_tasks` | 软删除任务（30秒内可恢复） | task_id, deleted_at |

## 故障排除

### 常见问题

**1. 编译错误 "cgo: C compiler not found"**
```bash
sudo apt-get install gcc  # Ubuntu/Debian
brew install gcc          # macOS
```

**2. 首次启动 "INITIAL_ADMIN_EMAIL and INITIAL_ADMIN_PASSWORD required"**
确保设置了环境变量：
```bash
export INITIAL_ADMIN_EMAIL="admin@example.com"
export INITIAL_ADMIN_PASSWORD="$(openssl rand -base64 32)!aA1"
```

**3. WebSocket 连接失败**
- 开发环境检查 `ws://localhost:8080/ws` 是否可达
- 生产环境确保启用 WSS（SSL/TLS）
- 检查 `ENFORCE_WS_ENCRYPTION` 设置

**4. 数据库锁定错误**
- 确保没有其他进程访问数据库
- SQLite 支持 WAL 模式，但并发写入有限制

**5. Android 模拟器连接问题**
- 使用 `10.0.2.2` 而非 `localhost` 访问主机服务
- 确保后端允许模拟器 IP 访问（CORS）

**6. Token 过期清理**
- 刷新令牌每7天过期
- 重新登录获取新令牌对

更多故障排除请参考 [DEPLOYMENT.md](DEPLOYMENT.md)。

## 贡献

欢迎提交问题和拉取请求！请确保：
- 代码符合项目风格指南（见 [AGENTS.md](AGENTS.md)）
- 运行所有测试
- 提交清晰的提交消息

## 许可证

MIT License

## 相关文档

- [AGENTS.md](AGENTS.md) - 开发者指南（给 AI 代理的编码指南）
- [DEPLOYMENT.md](DEPLOYMENT.md) - 详细部署指南
- [docs/ui_revamp_plan.md](docs/ui_revamp_plan.md) - UI 改版与工程化实施方案
- [SECURITY_REVIEW.md](SECURITY_REVIEW.md) - 安全审查报告
- [ANDROID_INTEGRATION_GUIDE.md](ANDROID_INTEGRATION_GUIDE.md) - Android 集成指南
- [docs/android-device-acceptance.md](docs/android-device-acceptance.md) - Android 真机验收人工测试流程
- [NOTIFICATION_IMPLEMENTATION_COMPLETE.md](NOTIFICATION_IMPLEMENTATION_COMPLETE.md) - 通知系统实现报告

---

**版本**: 2.0.0
**状态**: 生产就绪 ✅
