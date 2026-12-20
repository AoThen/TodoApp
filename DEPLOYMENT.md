# 部署和运行指南

> 本指南与实际实现保持同步：后端为多阶段 Dockerfile + 非 root 容器，前端为 Vite 构建，
> Android 服务端地址由 Gradle 构建参数注入。Docker 部署细节另见 `DOCKER_DEPLOYMENT.md`。

## 环境要求

### 后端 (Go)
- Go 1.26.12 或更高版本（与 `go.mod` 的 `go 1.26.12` 对齐，含标准库安全修复；CI 按 go-version-file 自动取用）
- GCC 编译器（用于 SQLite CGO 支持，`CGO_ENABLED=1` 静态编译）
- SQLite3

### 前端 (React/TypeScript)
- Node.js 22（与 CI 的 `setup-node` 一致）
- npm（构建使用 `npm ci`，依赖锁定于 `web/package-lock.json`）

### Android
- Android Studio 或 Android SDK
- JDK 17
- Gradle（仓库自带 wrapper）

---

## 快速开始

### 1. 环境变量设置

```bash
# 复制环境变量模板
cp .env.example .env

# 编辑 .env 文件，必须设置：
# JWT_SECRET：openssl rand -hex 32 生成（32 字节十六进制）
# DEVICE_KEY_KEK：openssl rand -hex 32 生成（64 位 hex，与 JWT_SECRET 必须独立）
# INITIAL_ADMIN_EMAIL / INITIAL_ADMIN_PASSWORD：生产首启必须提供（密码 ≥16 字节且通过强度校验）
```

### 2. 后端部署

#### Ubuntu/Debian (推荐)
```bash
# 安装 GCC（SQLite 需要）
sudo apt-get update
sudo apt-get install gcc

# 设置环境变量
export JWT_SECRET="<openssl rand -hex 32>"
export DEVICE_KEY_KEK="<openssl rand -hex 32>"
export ENVIRONMENT=development

# 运行开发服务器
go run main.go

# 或构建后运行（启用 FTS5 全文搜索构建标签）
CGO_ENABLED=1 go build -tags sqlite_fts5 -o todoapp-server .
./todoapp-server
```

#### macOS
```bash
# macOS 通常已包含 GCC
export JWT_SECRET="<openssl rand -hex 32>"
export DEVICE_KEY_KEK="<openssl rand -hex 32>"
export ENVIRONMENT=development

go run main.go
```

#### 生产部署（systemd）

仓库不附带 service 文件；按下面模板自行创建 `/etc/systemd/system/todoapp.service`
（二进制需按上面的构建方式编译，数据文件放在可写目录并预先 `chown` 给运行用户）。
密钥等敏感项写进独立环境文件 `/etc/todoapp/todoapp.env`（权限 600）。
注意 systemd 的 `EnvironmentFile` 不支持行尾注释，注释必须独占一行：

```ini
[Unit]
Description=TodoApp Server
After=network.target

[Service]
Type=simple
User=todoapp
WorkingDirectory=/opt/todoapp
ExecStart=/opt/todoapp/todoapp-server
Environment=ENVIRONMENT=production
Environment=SERVER_URL=https://todo.example.com
Environment=WS_ALLOWED_ORIGINS=https://todo.example.com
# 必须置于 TLS 反代（nginx/caddy）之后：填写受信代理地址段（示例为本机回环）
Environment=TRUSTED_PROXY_CIDRS=127.0.0.1/32
# 密钥等敏感项（JWT_SECRET / DEVICE_KEY_KEK / INITIAL_ADMIN_*）写入独立环境文件
EnvironmentFile=/etc/todoapp/todoapp.env
Restart=always

[Install]
WantedBy=multi-user.target
```

生产模式约束（`ENVIRONMENT=production` 时由代码校验，缺失或不合规即启动失败）：
`JWT_SECRET`、`DEVICE_KEY_KEK`、`SERVER_URL`（对外 https 地址）、`WS_ALLOWED_ORIGINS`；
`INITIAL_ADMIN_EMAIL/INITIAL_ADMIN_PASSWORD` 仅空库首次启动创建管理员时必须。
`ENVIRONMENT` 未设置时默认按 `development` 运行（不启用生产校验，不可直接上线）。
生产模式还要求请求经 TLS 或受信代理（`TRUSTED_PROXY_CIDRS` 且带 `X-Forwarded-Proto: https`），
直接裸跑 `:8080` 对外会返回 426。

#### Docker 部署

仓库自带多阶段 `Dockerfile`（前端 Vite 构建 + Go 静态编译 + 非 root 运行 + 健康检查），
以及 `docker-compose.yml`（含可选 nginx 反代 profile）。CI 还会把通过全部门禁的构建发布为
GHCR 镜像 `ghcr.io/<owner>/todoapp:latest` 与不可变版本 tag `sha-<7位短SHA>`，
可直接拉取发布版部署：

```bash
# 方式一：使用 CI 发布的 GHCR 镜像（事故时可用 sha- 版本 tag 回滚）
docker login ghcr.io
docker pull ghcr.io/<your-owner>/todoapp:sha-<commit短SHA>

# 方式二：本地构建
docker build -t todoapp:local .
```

环境变量按 `.env.docker` 模板配置（`JWT_SECRET`、`DEVICE_KEY_KEK`、`SERVER_URL`、
`WS_ALLOWED_ORIGINS`、`INITIAL_ADMIN_*` 等必填项），详见 `DOCKER_DEPLOYMENT.md`。
数据卷 `todoapp-data` 持久化 SQLite 数据库，备份/恢复流程见 `DOCKER_DEPLOYMENT.md#备份数据库`。

### 3. 前端部署

前端为 Vite 项目（非 CRA）。

#### 开发环境
```bash
cd web

# 安装依赖（锁定文件）
npm ci

# 设置 API 基址（可选，缺省为同源相对路径 /api/v1，经反代部署时保持默认即可）
echo "VITE_API_URL=http://localhost:8080/api/v1" > .env.local

# 启动开发服务器（端口 3000，见 web/vite.config.ts）
npm run dev
```

#### 生产构建
```bash
cd web
npm ci
npm run build        # 产物在 web/build（Vite outDir 配置），无 sourcemap
```

Docker 构建在 `frontend-builder` 阶段自动执行 `npm run build` 并把产物打进镜像；
`STATIC_DIR` 环境变量可改静态目录（缺省 `web/build`）。

#### 部署到 Nginx
仓库 `nginx.conf` 已提供完整反代配置（443 TLS + 80 跳转 + WebSocket 升级 + 安全头），
compose 中以 `--profile with-nginx` 启用：`/`、`/api/`、`/ws` 均反代至后端 8080
（静态资源与 SPA 回退由后端 `serveStaticHandler` 提供）。若自行托管静态资源，
需在你的 nginx 配置 `location / { try_files $uri $uri/ /index.html; }`，
并把 `/api/` 代理至后端。

### 4. Android 部署

#### 开发调试
```bash
cd android

# 连接设备或启动模拟器
adb devices

# 安装调试版本（模拟器访问宿主后端：默认 BuildConfig.SERVER_URL=http://10.0.2.2:8080/api/v1/）
./gradlew installDebug

# 查看日志
adb logcat | grep todoapp
```

#### 生产构建

服务端地址在**构建期**经 BuildConfig 注入，不在代码里改 BASE_URL：

```bash
cd android

# 指定生产服务端地址构建 Release APK
./gradlew assembleRelease -PSERVER_URL="https://your-host/api/v1/" -PrequireReleaseSigning=true
```

签名密钥经 `keystore.properties`（gitignore 排除）配置；CI 的 release 流水线
（`.github/workflows/app.yml`）用仓库 Secrets 注入签名材料并附模拟器冒烟测试。

---

## 配置说明

### 后端配置

#### 数据库
默认使用 SQLite 文件 `todoapp.db`。可以修改：
```go
// main.go
db.InitDB("todoapp.db")
```

#### 端口
默认端口 8080。可以通过环境变量修改：
```bash
export SERVER_PORT=3000
```

#### 安全设置
- `JWT_SECRET`: 必须，`openssl rand -hex 32` 生成（32 字节十六进制，与 DEVICE_KEY_KEK 独立）
- `DEVICE_KEY_KEK`: 必须，设备密钥库内封装包装密钥（64 位 hex，仅服务端持有）
- `INITIAL_ADMIN_EMAIL` / `INITIAL_ADMIN_PASSWORD`: 生产首启必须（密码 ≥16 字节）
- `SERVER_URL`: 生产必须，对外 https 地址（写入配对二维码）
- `WS_ALLOWED_ORIGINS`: 生产必须，WebSocket 前端域名白名单（逗号分隔）
- `ENVIRONMENT`: development 或 production
- `TRUSTED_PROXY_CIDRS`: 经反代部署时必填，受信代理 IP 段（否则登录限流按代理 IP 计数失效）
- `ALLOWED_ORIGINS`: 可选，CORS 来源白名单（同源反代部署可省略）
- `MAX_LOGIN_ATTEMPTS`: 最大登录尝试次数（默认 5）
- `LOGIN_ATTEMPT_WINDOW`: 尝试窗口期（默认 15m）
- `LOCKOUT_DURATION`: 账户锁定时长（默认 30m）
- `RATE_LIMIT_PER_MINUTE`: 每IP每分钟请求限流（默认 600）

### 前端配置

#### API 端点
```bash
# web/.env.local（Vite 约定，.env 亦可）
VITE_API_URL=http://localhost:8080/api/v1
```

缺省为同源相对路径 `/api/v1`；经 nginx 反代部署时保持默认即可。

#### 超时设置
默认 30 秒。可在 `web/src/services/api.ts` 中修改：
```typescript
const REQUEST_TIMEOUT = 30000;
```

### Android 配置

#### API 端点
服务端地址经 Gradle 构建参数注入 `BuildConfig.SERVER_URL`（`android/build.gradle.kts`）：

```bash
./gradlew assembleRelease -PSERVER_URL="https://your-host/api/v1/"
```

缺省值为 `http://10.0.2.2:8080/api/v1/`（模拟器访问宿主）；release 构建经
`-PrequireReleaseSigning=true` 强制 https 地址与签名配置校验。

#### 网络安全
`network_security_config.xml` 中仅开发域名（`10.0.2.2`/`localhost`）允许明文流量，
生产构建走系统 CA 校验（注：配置内注释所称"证书固定"未实现 pinning，勿据此做安全评估）：
```xml
<domain-config cleartextTrafficPermitted="true">
    <domain includeSubdomains="true">localhost</domain>
</domain-config>
```

---

## 常见问题

### 后端问题

**Q: 编译错误 "cgo: C compiler not found"**

A: 需要安装 GCC 编译器：
```bash
# Ubuntu/Debian
sudo apt-get install gcc

# CentOS/RHEL
sudo yum install gcc

# macOS
xcode-select --install
```

**Q: SQLite 错误 "database is locked"**

A: 已启用 WAL 模式，但仍可能发生。确保只有一个服务器实例运行。

**Q: JWT 密钥错误**

A: 确保设置了 JWT_SECRET 环境变量，且长度至少 32 字符。

### 前端问题

**Q: API 请求失败**

A: 检查：
1. 后端服务器是否运行
2. CORS 配置是否正确
3. API URL 是否正确
4. 令牌是否有效

**Q: 构建失败**

A: 清除依赖目录与构建缓存后按锁定文件重装：
```bash
rm -rf node_modules dist
npm ci
npm run build
```

### Android 问题

**Q: 无法连接到本地服务器**

A: Android 模拟器中使用 `10.0.2.2` 而非 `localhost`。

**Q: 构建失败 "SDK location not found"**

A: 在 `local.properties` 中设置 SDK 路径：
```properties
sdk.dir=/path/to/android/sdk
```

---

## 监控和日志

### 后端日志
```bash
# 查看实时日志
journalctl -u todoapp -f

# 查看错误日志
journalctl -u todoapp -p err
```

### 数据库维护
```bash
# 清理过期令牌（可通过 API 调用）
# 或手动执行：
sqlite3 todoapp.db "DELETE FROM tokens WHERE expires_at < datetime('now');"

# 清理旧登录日志
sqlite3 todoapp.db "DELETE FROM login_logs WHERE timestamp < datetime('now', '-30 days');"
```

### 性能监控
```bash
# 检查进程
ps aux | grep todoapp-server

# 检查内存使用
top -p $(pidof todoapp-server)

# 检查连接数
netstat -an | grep :8080 | wc -l
```

---

## 备份和恢复

Docker 部署统一使用 [Docker 备份与恢复流程](DOCKER_DEPLOYMENT.md#备份数据库)。

非 Docker 部署可使用 `sqlite3` 的 `.backup` 创建一致性快照；快照通过 `PRAGMA integrity_check` 和应用表检查后再发布。恢复前停止全部数据库写入者、检查输入并创建回滚快照，使用 `.restore` 应用快照，不要直接覆盖 SQLite 主库或删除 WAL、SHM、journal。恢复后先核对密钥、会话状态及客户端同步基线，再恢复业务流量。

---

## 部署形态约束（单实例）

本服务为**单实例部署**，以下约束不可违反：

- **不得多副本水平扩展**：使用 SQLite（WAL 模式，单写者）。进程内状态均为单进程持有——登录尝试表、per-IP 限流表、admin 配置热更新的 `rtConfig` 内存副本。多副本将导致限流/锁定互相不一致、配置热更新分叉。如需扩展，须先迁移 PostgreSQL 并将限流/锁改为分布式实现。
- **SQLite 写吞吐边界**：所有写事务串行执行，吞吐受磁盘 fsync 速率约束（已通过 WAL + `synchronous=NORMAL` + `busy_timeout` 调优）。突发批量写入排队延迟可达秒级；大规模写入场景须评估或迁移 PG。
- **回滚要点**：回滚前先用 `.backup` 做一致性快照并验证 `PRAGMA integrity_check`（流程见上节）。Web 端 IndexedDB 已升至 DB_VERSION=2（新增 `by-server-id` 索引），**回滚 Web 代码时不得降版本号**，否则 v2 库无法用 v1 代码打开。更换 `DEVICE_KEY_KEK` 会使库内全部已包装设备密钥失效，全部设备须重新配对。

### Web 设备密钥威胁模型（简述）

- Web 端设备密钥（配对时由服务端下发包装）存储于 localStorage，仅用于实时消息（WebSocket）加密；Web 本身不做 HTTP 请求体加密（`X-Encrypted` 仅 Android 与 WS 通道）。
- 服务端强制加密仅在带 body 的 `/sync` 与非 GET `/tasks` 生效（Android 通道）；Web 通道的密钥若被 XSS 读取，攻击面限于实时消息解密与冒充该设备连接 WS。
- Web 密钥不可用时实时通道握手被拒（服务端 fail-closed），**不降级为明文**；`ENFORCE_WS_ENCRYPTION` 仅约束"声明 encryption=false"这一种情形，production 默认开启。

---

## 生产环境检查清单

部署到生产环境前，确保：

- [ ] 设置 `ENVIRONMENT=production`
- [ ] 配置 `JWT_SECRET`（`openssl rand -hex 32`）与独立的 `DEVICE_KEY_KEK`（同为 64 位 hex）
- [ ] 配置 `INITIAL_ADMIN_EMAIL` / `INITIAL_ADMIN_PASSWORD`（密码 ≥16 字节且通过强度校验）
- [ ] 配置 `SERVER_URL`（对外 https 域名）与 `WS_ALLOWED_ORIGINS`（前端域名白名单）
- [ ] 经反代部署时配置 `TRUSTED_PROXY_CIDRS` 为代理内网地址段（否则限流按同一 IP 计数，互相锁死）
- [ ] 启用 HTTPS/TLS（nginx 反代或等价 TLS 终结层）
- [ ] 使用强数据库密钥（上述两项密钥）；数据库文件权限 600
- [ ] 配置防火墙规则
- [ ] 设置日志轮转
- [ ] 实施备份策略（`make db-backup` 一致性快照 + 定期演练恢复，建议加 cron 调度）
- [ ] **保持单实例部署**（限流/登录计数/热配置均为进程内状态，多副本会使防护分叉；
      见"部署形态约束"）
- [ ] 使用 GHCR 版本 tag（`sha-` 前缀）部署，保留回滚能力
- [ ] 运行所有测试（CI 门禁）
- [ ] 进行安全审计

---

## 性能调优建议

### 后端
- 使用 PostgreSQL 替代 SQLite（高并发场景）
- 启用 GZIP 压缩
- 配置 CDN 静态资源
- 实施缓存层（Redis）
- 使用反向代理（Nginx）

### 前端
- 启用 Service Worker 缓存
- 使用 CDN 分发静态资源
- 启用 Brotli 压缩
- 实施代码分割
- 使用图片懒加载

### Android
- 使用 ProGuard 混淆
- 启用 APK 分片
- 优化图片资源
- 使用网络缓存

---

## 安全最佳实践

1. **定期更新依赖**
   ```bash
   go get -u ./...
   npm update
   ```

2. **使用 HTTPS**
   ```nginx
   ssl_certificate /path/to/cert.pem;
   ssl_certificate_key /path/to/key.pem;
   ```

3. **限制数据库访问**
   ```bash
   chmod 600 todoapp.db
   ```

4. **定期备份数据**
   按上述流程调度一致性快照，监控失败，并按期演练恢复。

5. **监控异常登录**
   - 检查 `login_logs` 表
   - 设置失败的登录尝试警报

---

## 联系和支持

如有问题，请检查：
1. 日志文件
2. 数据库状态
3. 环境变量配置
4. 网络连接

---

**最后更新**: 2026-12-20
