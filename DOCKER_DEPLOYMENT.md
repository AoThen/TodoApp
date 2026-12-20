# Docker 部署指南

本指南将帮助您使用 Docker 部署 TodoApp 应用。

## 前置要求

- Docker 20.10 或更高版本
- Docker Compose 2.0 或更高版本
- 至少 512MB 可用内存

---

## 快速开始

### 1. 克隆项目并进入目录

```bash
cd todoapp
```

### 2. 为生产配置环境变量与 TLS

复制 `.env.docker` 为 `.env`，限制文件权限（`chmod 600 .env`），再设置：

- 分别执行两次 `openssl rand -hex 32`，将结果分别填入 `JWT_SECRET` 和 `DEVICE_KEY_KEK`，不要复用。
- 首次部署填写 `INITIAL_ADMIN_EMAIL`、`INITIAL_ADMIN_PASSWORD`；使用独立的随机强密码（至少 16 字节）。
- `SERVER_URL` 填实际对外的 HTTPS 来源地址，`WS_ALLOWED_ORIGINS` 填允许使用 WebSocket 的前端来源。
- 把完整证书链和对应私钥分别放到 `nginx/ssl/cert.pem`、`nginx/ssl/key.pem`，不要提交到仓库。

### 3. 启动与检查

生产使用 `make deploy`（需要 Docker Compose v2），它发布 Nginx 的 `443`（TLS）与 `80`（仅用于 301 跳转 HTTPS），Go 的 `8080` 不直接对外。通过实际域名访问应用，并用 `https://你的域名/health` 检查 Nginx 到数据库的就绪链路。证书续签后执行 `docker compose --profile with-nginx exec nginx nginx -s reload`，并验证新证书已生效。

本机开发使用 `make run` 或 `make dev`，HTTP 只绑定 `127.0.0.1:8080`。开发项目使用独立的数据卷；用 `make DEV=1 logs`、`make DEV=1 stop` 管理开发容器。不要将开发配置用于生产。

### Web 客户端升级注意事项

升级后需要重新登录。新版按 API 地址和经服务器验证的账号 ID 单独保存缓存与待同步修改。旧版浏览器的共享数据库不会自动导入或删除，因为它无法可靠证明每项变更的归属。若已有用户，请在升级前用旧版完成同步并备份待处理数据；升级后不要直接清除浏览器站点数据来排除故障。

## Make 命令参考

| 命令 | 说明 |
|------|------|
| `make help` | 显示帮助信息 |
| `make build` | 构建 Docker 镜像 |
| `make run` | 启动容器 |
| `make stop` | 停止容器 |
| `make restart` | 重启容器 |
| `make logs` | 查看容器日志 |
| `make status` | 查看容器状态 |
| `make shell` | 进入容器 shell |
| `make clean` | 清理容器和镜像 |
| `make db-backup` | 备份数据库 |
| `make db-restore` | 恢复数据库 |
| `make health` | 健康检查 |
| `make rebuild` | 重新构建并启动 |

---

## Docker Compose 命令参考

### 基本操作

```bash
# 构建并启动
docker compose up -d

# 查看日志
docker compose logs -f todoapp

# 查看状态
docker compose ps

# 停止容器
docker compose down

# 重启容器
docker compose restart

# 重新构建
docker compose up -d --build
```

### 数据管理

```bash
# 进入数据库
docker compose exec todoapp sh -c "sqlite3 /app/data/todoapp.db"

# 备份数据库
make db-backup

# 恢复数据库
make db-restore BACKUP_FILE=backup/要恢复的快照.db CONFIRM_RESTORE=YES
```

### 调试

```bash
# 进入容器 shell
docker compose exec todoapp sh

# 查看资源使用
docker stats todoapp

# 查看日志（最近 100 行）
docker compose logs --tail=100 todoapp
```

---

## Dockerfile 说明

### 多阶段构建

Dockerfile 使用多阶段构建来最小化最终镜像体积：

#### 阶段 1: 前端构建器
- 使用 `node:22-alpine` 基础镜像
- 用 `npm ci`（锁定文件）安装依赖并构建 React 应用
- 输出：`/app/build` 目录（最终阶段复制到镜像内 `/app/web/build`）

#### 阶段 2: 后端构建器
- 使用 `golang:1.26-bookworm` 基础镜像
- 安装 GCC 和 SQLite 开发库
- 编译 Go 应用（静态链接）
- 输出：`todoapp-server` 可执行文件

#### 阶段 3: 最终镜像
- 使用 `alpine:3.21` 基础镜像（~5MB；3.19 已 EOL，勿降回）
- 只包含运行时依赖
- 复制前端和后端产物
- 最终镜像大小：~50MB

### 优化措施

1. **多阶段构建** - 只保留必要文件
2. **Alpine 基础镜像** - 最小化镜像体积
3. **静态链接** - 减少运行时依赖
4. **UPX 压缩** - 可选的进一步压缩
5. **非 root 用户** - 提高安全性
6. **健康检查** - 自动监控容器状态

---

## CI 发布门禁

服务器镜像不再由 `push` 直接构建推送，而是受 CI 门禁保护：

- `.github/workflows/ci.yml`（`name: CI`）在 `main` 分支 push 上运行 Go 单元/竞态、
  Web 单测与构建、Android 单测与 lint、Web E2E 等全部测试与门禁。
- `.github/workflows/docker.yml` 通过 `workflow_run` 在 **CI 成功（conclusion = success）
  且 head 分支为 `main`、来自主仓库**（排除 fork 的 PR）时触发，基于 CI 验证过的
  那个提交（`head_sha`）构建并推送 `ghcr.io/<repo>:latest`。
- 因此只有测试/门禁全绿的代码才会产出镜像；CI 失败则不会发布。
- 需要手动补发（如 CI 配置本身改动后）时，可在 Actions 页对
  "Publish Server Container Image" 使用 `workflow_dispatch`，基于当前 `main` HEAD 发布。

> 说明：`workflow_run` 与 `push` 属于不同 workflow，无法用 `needs` 直接串联，
> 故采用 `workflow_run + conclusion` 判定作为跨 workflow 的发布门禁。

---

## 环境变量配置

### 必需变量

| 变量 | 说明 | 示例 |
|------|------|------|
| `JWT_SECRET` | JWT 签名密钥（32 字节随机 hex） | `openssl rand -hex 32` |
| `DEVICE_KEY_KEK` | 设备密钥库内包装密钥（独立的 64 位 hex） | `openssl rand -hex 32` |
| `SERVER_URL` | 对外 https 地址（写入配对二维码） | `https://todo.example.com` |
| `WS_ALLOWED_ORIGINS` | WebSocket 前端域名白名单（逗号分隔） | `https://todo.example.com` |
| `INITIAL_ADMIN_EMAIL` | 初始管理员邮箱（仅空库首次启动生效） | `admin@example.com` |
| `INITIAL_ADMIN_PASSWORD` | 初始管理员密码（仅首启；≥16 字节且需通过强度校验） | `<强密码>` |

### 可选变量

| 变量 | 说明 | 默认值 |
|------|------|--------|
| `ENVIRONMENT` | 运行环境 | `production` |
| `SERVER_PORT` | 服务器端口 | `8080` |
| `DATABASE_URL` | 数据库路径 | `/app/data/todoapp.db` |
| `TZ` | 时区 | `Asia/Shanghai` |
| `ALLOWED_ORIGINS` | CORS 来源白名单（同源反代部署可留空） | 空 |
| `TRUSTED_PROXY_CIDRS` | 受信代理 IP 段（compose 中由 `TODOAPP_PROXY_IP` 推导） | nginx 固定内网 IP/32 |
| `MAX_LOGIN_ATTEMPTS` | 最大登录尝试 | `5` |
| `LOGIN_ATTEMPT_WINDOW` | 尝试窗口期 | `15m` |
| `LOCKOUT_DURATION` | 账户锁定时长 | `30m` |
| `ACCESS_TOKEN_DURATION` | 访问令牌有效期 | `15m` |
| `REFRESH_TOKEN_DURATION` | 刷新令牌有效期 | `168h` |
| `RATE_LIMIT_PER_MINUTE` | 每IP每分钟请求限流 | `600` |

---

## 持久化存储

Docker Compose 配置使用命名卷来持久化数据库：

```yaml
volumes:
  todoapp-data:
    driver: local
```

数据库存储在容器的 `/app/data/todoapp.db`。

### 备份数据库

宿主机需要 `flock`（通常由 `util-linux` 提供）。运行 `make db-backup`，将经过 SQLite 完整性和基本结构检查的快照保存到 `backup/`。用 `DEV=1` 操作开发项目。不要复制运行中的主库或删除 WAL、SHM、journal 文件。把快照加密后存到独立位置，并通过安全渠道另存对应的 `DEVICE_KEY_KEK`；快照校验不能证明密钥可用。

### 恢复数据库

1. 在维护窗口暂停其他发布和维护，确认选择了正确的 Compose 项目与快照。
2. 运行 `make db-restore BACKUP_FILE=backup/要恢复的快照.db CONFIRM_RESTORE=YES`。输入先校验，再停止应用；脚本保存 `backup/pre_restore_*.db` 作为回滚点，然后恢复并重新校验。失败返回非零，停止后的应用不会自动重启。
3. 保持入口隔离，使用与快照匹配的 `DEVICE_KEY_KEK`。恢复旧快照可能恢复当时的会话状态：使用新的 `JWT_SECRET` 使旧令牌失效，并检查恢复后的用户、密码与权限。先保全客户端尚未同步的修改，再重建客户端同步基线；恢复前的游标可能超前，不能直接继续同步。当前版本没有自动重建基线的协议，未完成处理前不要恢复用户流量。
4. 内部启动并核对数据库就绪、抽样任务与关键业务链路后，才恢复入口流量。使用隔离环境演练回滚，并记录数据损失窗口和恢复耗时。

---

## 使用 Nginx 反向代理

### 启用 Nginx

```bash
docker compose --profile with-nginx up -d
```

### 配置说明

Nginx 配置文件：`nginx.conf`

主要功能：
- 静态文件服务
- API 反向代理
- Gzip 压缩
- 健康检查

### SSL/HTTPS 配置

1. 获取 SSL 证书（Let's Encrypt 或其他 CA）

2. 将证书文件放在 `nginx/ssl/` 目录：
   - `cert.pem` - 证书文件
   - `key.pem` - 私钥文件

3. `nginx.conf` 的 443 server 块始终启用（缺证书容器会启动失败），放入证书后重建/重启容器：

4. 重启容器：
   ```bash
   docker compose restart
   ```

---

## 生产部署检查清单

### 安全性

- [ ] 设置强 `JWT_SECRET`
- [ ] 使用 HTTPS/TLS
- [ ] 限制网络访问（防火墙）
- [ ] 使用非 root 用户运行
- [ ] 定期更新镜像
- [ ] 配置日志轮转

### 性能

- [ ] 设置资源限制
- [ ] 启用健康检查
- [ ] 配置日志收集
- [ ] 监控资源使用
- [ ] 配置自动重启策略

### 可靠性

- [ ] 配置数据备份
- [ ] 测试恢复流程
- [ ] 设置监控告警
- [ ] 准备灾难恢复计划

---

## 故障排除

### 容器无法启动

```bash
# 查看详细日志
docker compose logs todoapp

# 检查环境变量
docker compose config

# 验证配置
docker compose config --resolve-image-digests
```

### 数据库锁定

检查是否有并行的写入、备份或恢复，以及磁盘容量。不要删除正在使用的 SQLite 日志文件；需要恢复时使用上述快照流程。

### 健康检查失败

```bash
# 手动检查
curl http://localhost:8080/api/v1/health

# 查看容器状态
docker compose ps
```

### 内存不足

```bash
# 增加内存限制（编辑 docker-compose.yml）
deploy:
  resources:
    limits:
      memory: 1G
```

### 网络问题

```bash
# 检查网络
docker network ls
docker network inspect todoapp_todoapp-network

# 重新创建网络
docker compose down
docker compose up -d
```

---

## 监控和日志

### 查看日志

```bash
# 实时日志
docker compose logs -f

# 最近 100 行
docker compose logs --tail=100

# 仅错误日志
docker compose logs | grep ERROR
```

### 资源监控

```bash
# 实时监控
docker stats todoapp

# 使用 Make
make monitor
```

### 健康检查

```bash
# 使用 Make
make health

# 或手动
curl http://localhost:8080/api/v1/health
```

---

## 更新部署

### 更新镜像

```bash
# 拉取最新代码
git pull

# 重新构建
docker compose up -d --build

# 或使用 Make
make rebuild
```

### 更新与回滚（单实例）

本服务为单实例部署（SQLite 单写者 + 进程内限流/登录计数），**不得多副本水平扩展**，
`docker compose up -d --scale todoapp=2` 不可用（固定 `container_name` 且进程内状态无法共享）。

```bash
# 更新：拉取 CI 推送的新镜像（latest + sha-<短SHA> 版本 tag）
docker compose pull todoapp
docker compose up -d todoapp

# 回滚：把 image 指向上一个 sha-<旧SHA> tag 后重建即可（版本 tag 保留最近 5 版）
```

---

## 性能优化

### 减小镜像大小

1. 使用 `.dockerignore` 排除不必要文件
2. 使用多阶段构建
3. 启用 UPX 压缩（在 Dockerfile 中取消注释）

### 提升启动速度

1. 使用缓存层（Docker 自动处理）
2. 预编译依赖（在 Dockerfile 中优化）
3. 使用 `--no-cache` 强制重新构建

### 提升运行性能

1. 增加资源限制
2. 调整数据库连接池
3. 启用 HTTP/2（Nginx）

---

## 安全最佳实践

1. **使用最小权限原则**
   - 容器内使用非 root 用户运行
   - 限制网络访问
   - 使用只读文件系统（如适用）

2. **定期更新**
   ```bash
   docker compose pull
   docker compose up -d
   ```

3. **扫描镜像漏洞**
   ```bash
   docker scan todoapp:latest
   ```

4. **使用 secrets 管理敏感数据**
   ```yaml
   secrets:
     jwt_secret:
       file: ./secrets/jwt_secret.txt
   ```

---

## 常见问题

### Q: 镜像大小是多少？

A: 最终镜像大约 50MB，取决于前端构建产物大小。

### Q: 如何自定义端口？

A: 修改 `docker-compose.yml` 中的端口映射：
```yaml
ports:
  - "3000:8080"  # 宿主机端口:容器端口
```

### Q: 如何配置 HTTPS？

A: 参考"使用 Nginx 反向代理"章节。

### Q: 数据存储在哪里？

A: 数据存储在 Docker 命名卷 `todoapp-data` 中。

### Q: 如何备份数据？

A: 使用 `make db-backup`。不要复制运行中的 SQLite 主库。

---

## 相关资源

- [Docker 官方文档](https://docs.docker.com/)
- [Docker Compose 文档](https://docs.docker.com/compose/)
- [Alpine Linux](https://alpinelinux.org/)
- [项目 README](README.md)
- [部署指南](DEPLOYMENT.md)

---

**最后更新**: 2026-12-20
**版本**: 1.0.0
