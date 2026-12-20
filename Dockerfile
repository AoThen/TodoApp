# 构建阶段 1: 前端 (React)
FROM node:22-alpine AS frontend-builder

WORKDIR /app

# 复制前端依赖文件
COPY web/package*.json ./

# 用锁定文件做可复现安装（package-lock.json 已提交，未被 .dockerignore 排除）
RUN npm ci && npm cache clean --force

# 复制前端源代码
COPY web/ ./

# 构建前端（生产模式）
RUN npm run build

# 构建阶段 2: 后端 (Go)
# 基础镜像须与 go.mod 的 go 指令（当前 1.26）匹配：过旧的 toolchain 无法构建新依赖
FROM golang:1.26-bookworm AS backend-builder

# 安装必要的构建工具
RUN apt-get update && apt-get install -y --no-install-recommends \
    gcc libc6-dev sqlite3 \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

# 复制 go 依赖文件
COPY go.mod go.sum ./

# 下载依赖（利用 Docker 缓存）
RUN go mod download

# 复制源代码
COPY . .

# 构建后端（静态链接，使用 upx 压缩）；sqlite_fts5 启用 SQLite 全文搜索
RUN CGO_ENABLED=1 go build -tags sqlite_fts5 \
    -ldflags="-s -w -linkmode external -extldflags '-static'" \
    -o todoapp-server \
    .

# 可选：使用 upx 压缩可执行文件
# RUN apk add --no-cache upx && upx --best --lzma todoapp-server

# 最终阶段：运行时镜像（Alpine 3.19 已于 2025-11 EOL，运行基础镜像须保持在受支持版本）
FROM alpine:3.21

# 安装运行时依赖（sqlite 提供 sqlite3 CLI，供 make db-backup 做一致性快照）
RUN apk add --no-cache \
    ca-certificates \
    tzdata \
    sqlite-libs \
    sqlite

# 创建非 root 用户
RUN addgroup -g 1000 appgroup && \
    adduser -D -u 1000 -G appgroup appuser

# 设置工作目录
WORKDIR /app

# 从构建阶段复制后端可执行文件
COPY --from=backend-builder --chown=appuser:appgroup /app/todoapp-server .

# 从构建阶段复制前端静态文件
COPY --from=frontend-builder --chown=appuser:appgroup /app/build ./web/build

COPY --chown=appuser:appgroup scripts/sqlite-maintenance.sh /app/sqlite-maintenance.sh

# 复制环境变量模板
COPY --chown=appuser:appgroup .env.example .env.example

# 创建数据库目录
RUN mkdir -p /app/data && \
    chown -R appuser:appgroup /app/data

# 设置时区（可选，根据需要修改）
ENV TZ=Asia/Shanghai

# 切换到非 root 用户
USER appuser

# 暴露端口
EXPOSE 8080

# 健康检查
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget --quiet --tries=1 --spider http://127.0.0.1:8080/api/v1/ready || exit 1

# 设置环境变量
ENV ENVIRONMENT=production
ENV DATABASE_URL=/app/data/todoapp.db

# 启动命令
CMD ["./todoapp-server"]
