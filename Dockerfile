# supd Dockerfile — 多阶段 CI 构建版
# 两个平台（amd64 / arm64）均集成 tjs 运行时
# tjs 二进制由 CI 原生编译后注入 build context，路径：./tjs
# supd 自带 PID 1 能力（PR_SET_CHILD_SUBREAPER + SIGCHLD 回收），无需 tini/dumb-init

# ---------- Stage 1: 前端构建 ----------
FROM node:24-alpine AS web-builder
WORKDIR /web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
# 用 npx 临时调用锁定的 pnpm@11.29.1（与 web/package.json packageManager 对齐）
RUN npx -y pnpm@11.29.1 install --frozen-lockfile
COPY web/ ./
RUN npx -y pnpm@11.29.1 build

# ---------- Stage 2: 后端构建 ----------
FROM golang:1.26-alpine AS go-builder
ARG VERSION=dev
ARG BUILD_TIME=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web-builder /web/dist ./web/dist
RUN CGO_ENABLED=0 go build -tags '!dev' \
    -ldflags "-s -w -X main.version=${VERSION} -X main.buildTime=${BUILD_TIME}" \
    -o /supd ./cmd/supd/

# ---------- Stage 3: 最终运行时（amd64 / arm64 统一，均含 tjs）----------
FROM alpine:3.21 AS runtime
LABEL org.opencontainers.image.title="supd" \
      org.opencontainers.image.description="Lightweight process supervisor for home NAS" \
      org.opencontainers.image.source="https://github.com/qq859952722/supd" \
      org.opencontainers.image.licenses="MIT"

# 安装运行时依赖与常用工具（总增量约 13.2 MB，控制在 20 MB 预算内）
# - ca-certificates/tzdata: TLS 根证书 + 时区数据（基础）
# - bash/curl: Shell + HTTP 客户端（基础，扩展脚本常用）
# - openssl: TLS 工具（生成证书、测试 HTTPS、加解密）
# - wget: 下载工具（扩展脚本常用，比 curl 更简单）
# - unzip/bzip2/xz/zstd: 常见解压格式（zip/bz2/xz/zst）
# - 7zip: 7z + RAR 解压（Alpine 3.20 中 7zip 包同时提供 p7zip 兼容与 7z/7zz 命令）
# - coreutils: GNU 核心工具完整版（stat/dd/sha256sum 等，替代 busybox 简化版）
# - findutils: GNU find/xargs（比 busybox 版支持更多参数）
# - lsof: 查看打开的文件/端口占用（诊断文件锁、端口冲突）
# - file: 文件类型检测
# - tree: 目录树可视化（调试用）
# - iproute2: ip/ss 命令（现代 Linux 网络配置与 socket 查看）
# - iputils: ping/tracepath/arping（网络诊断，meta 包含 4 个子工具）
# - bind-tools: dig/nslookup/host（DNS 查询）
# - socat: 网络中继/端口转发（Docker 内端口映射调试常用）
# - netcat-openbsd: nc 命令（网络调试瑞士军刀）
# - psmisc: killall/pstree/fuser（进程管理）
# - procps-ng: ps/top/free 完整版（比 busybox 版功能更全）
# - util-linux: 更多系统工具
# - shadow: 标准用户/组管理命令（useradd/groupadd/usermod/groupmod/userdel/groupdel）
# - jq: JSON 处理（API 响应解析、配置生成）
# - nano: 轻量编辑器（容器内快速编辑配置）
# - dropbear: 轻量 SSH 服务器（~500KB），支持公钥认证 + SFTP 子系统，端口 2222
#   host key 由 dropbear 服务通过 -R 参数在首次启动时动态生成（避免镜像硬编码密钥导致所有容器共享相同密钥）
#   dropbear 作为 supd 管理的服务启动（见 services/dropbear-ssh/service.yaml），不由容器 entrypoint 启动
# - openssh-sftp-server: SFTP 服务端二进制（dropbear 的 SFTP 子系统依赖此包）
RUN apk add --no-cache \
        ca-certificates tzdata bash curl \
        openssl wget \
        unzip bzip2 xz zstd 7zip \
        coreutils findutils lsof file tree \
        iproute2 iputils bind-tools socat netcat-openbsd \
        psmisc procps-ng util-linux shadow \
        jq nano \
        dropbear openssh-sftp-server \
        libffi libstdc++ libgcc \
    && addgroup -S supd && adduser -S -G supd -h /etc/supd supd \
    && mkdir -p /etc/dropbear

# 稳定层：包装脚本内容不随 supd/tjs 二进制版本变化
RUN printf '#!/bin/sh\ncase "$1" in\n  run|eval|test|serve|bundle|compile|app|-v|--version|-h|--help)\n    exec /usr/local/bin/tjs-bin "$@" ;;\n  *)\n    exec /usr/local/bin/tjs-bin run "$@" ;;\nesac\n' \
      > /usr/local/bin/tjs \
    && chmod +x /usr/local/bin/tjs

# 独立二进制层：更新 supd 时复用基础系统、tjs 和包装脚本层
COPY --link --chmod=755 --from=go-builder /supd /usr/local/bin/supd

# tjs 二进制：由 CI 在 Alpine 容器中编译（musl 链接），复制到 build context 根目录（./tjs）
# 重要：必须在 Alpine 中编译，glibc 链接的二进制无法在 Alpine(musl) 运行
# 运行时依赖 libffi/libstdc++/libgcc（已在上方 apk add 中安装）
COPY --link --chmod=755 tjs /usr/local/bin/tjs-bin

RUN mkdir -p /etc/supd/runtimes /var/log/supd \
    && ln -s /usr/local/bin/tjs /etc/supd/runtimes/tjs \
    && chown -R supd:supd /etc/supd /var/log/supd

WORKDIR /etc/supd
# 将 runtimes 目录加入 PATH，使扩展/服务脚本可直接通过名字调用其中安装的运行时工具
# （supd 通过 config.runtimes 映射以绝对路径启动 runtime，此处仅为脚本内部调用提供便利）
ENV PATH="/etc/supd/runtimes:${PATH}"
# 默认时区 Asia/Shanghai（日志时间戳、扩展脚本等容器内进程均按此时区）
# Go 进程在启动时也会读取 TZ 设置 time.Local；docker run -e TZ=... 可覆盖
ENV TZ=Asia/Shanghai
# 默认以 root 运行（与 docker-compose.yml / README / 规格 §2795 推荐一致，支持 run_as 用户切换、dropbear-ssh 与虚拟系统隔离；
# 如需非 root 最小权限模式，可通过 docker run --user supd 覆盖，supd 将在启动时输出受限能力警告）
USER root
EXPOSE 7979 2222
VOLUME ["/etc/supd", "/var/log/supd"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD curl -fsS http://127.0.0.1:7979/api/health || exit 1
ENTRYPOINT ["/usr/local/bin/supd"]
CMD ["--workdir", "/etc/supd", "run"]
STOPSIGNAL SIGTERM
