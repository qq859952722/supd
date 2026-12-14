#!/usr/bin/env bash
# 构建 supd 虚拟系统 Debian 12 (bookworm) Slim RootFS 压缩包：
# - APT 源替换为清华 TUNA 镜像源（mirrors.tuna.tsinghua.edu.cn）
# - 预装 curl、wget、ca-certificates、jq、procps、less、nano、tar、gzip、xz-utils、unzip、tzdata、iputils-ping、net-tools 等基础工具
#
# 用法：
#   ./scripts/build-debian-slim-rootfs.sh <output.tar.gz> [amd64|arm64]
set -euo pipefail

OUTPUT="${1:-dist/supd-rootfs-debian12-slim-amd64.tar.gz}"
ARCH="${2:-$(dpkg --print-architecture 2>/dev/null || echo amd64)}"

mkdir -p "$(dirname "${OUTPUT}")"
ABS_OUTPUT="$(cd "$(dirname "${OUTPUT}")" && pwd)/$(basename "${OUTPUT}")"

PACKAGES=(
  ca-certificates
  curl
  wget
  jq
  procps
  iputils-ping
  net-tools
  less
  nano
  tar
  gzip
  xz-utils
  unzip
  tzdata
)

# 在具备 Docker 的环境（如 GitHub Actions CI）中使用官方 debian:bookworm-slim 镜像构建
if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
  echo ">>> 使用 Docker (debian:bookworm-slim, linux/${ARCH}) 构建 RootFS..."
  CID="$(docker create --platform "linux/${ARCH}" debian:bookworm-slim /bin/sh -c "
    set -eu
    export DEBIAN_FRONTEND=noninteractive

    # 先通过官方源/清华 HTTP 源安装 ca-certificates，再切换为 HTTPS 清华 TUNA 源
    rm -f /etc/apt/sources.list /etc/apt/sources.list.d/debian.sources
    cat > /etc/apt/sources.list.d/debian.sources <<'EOF'
Types: deb
URIs: http://mirrors.tuna.tsinghua.edu.cn/debian
Suites: bookworm bookworm-updates bookworm-backports
Components: main contrib non-free non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg

Types: deb
URIs: http://mirrors.tuna.tsinghua.edu.cn/debian-security
Suites: bookworm-security
Components: main contrib non-free non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
EOF

    apt-get update
    apt-get install -y --no-install-recommends ${PACKAGES[*]}

    # ca-certificates 已就绪，切换为 HTTPS 清华 TUNA 源
    sed -i 's|http://mirrors.tuna.tsinghua.edu.cn|https://mirrors.tuna.tsinghua.edu.cn|g' /etc/apt/sources.list.d/debian.sources

    # 清理缓存，减小归档体积
    apt-get clean
    rm -rf /var/lib/apt/lists/* /var/cache/apt/archives/*.deb /tmp/* /var/tmp/*
  ")"
  trap 'docker rm -f "${CID}" >/dev/null 2>&1 || true' EXIT

  docker start -a "${CID}"
  echo ">>> 导出 RootFS 至 ${ABS_OUTPUT}..."
  TMP_OUTPUT="${ABS_OUTPUT}.tmp.$$"
  trap 'rm -f "${TMP_OUTPUT}"; docker rm -f "${CID}" >/dev/null 2>&1 || true' EXIT
  docker export "${CID}" | gzip -9 > "${TMP_OUTPUT}"
  mv -f "${TMP_OUTPUT}" "${ABS_OUTPUT}"
  echo ">>> 完成: $(ls -lh "${ABS_OUTPUT}")"
  exit 0
fi

# 无 Docker 环境回退：使用清华 TUNA LXC 官方 Debian 12 rootfs + unshare -rm 组装
if command -v unshare >/dev/null 2>&1 && command -v curl >/dev/null 2>&1; then
  echo ">>> 未检测到 Docker，回退使用清华 TUNA Debian 12 rootfs + unshare -rm 构建 (${ARCH})..."
  LXC_BASE="https://mirrors.tuna.tsinghua.edu.cn/lxc-images/images/debian/bookworm/${ARCH}/default"
  LATEST="$(curl -fsSL "${LXC_BASE}/" | grep -oE '20[0-9]{6}_[0-9]{2}:[0-9]{2}' | sort -u | tail -n 1)"
  if [ -z "${LATEST}" ]; then
    echo "错误：无法从 ${LXC_BASE}/ 获取最新 Debian 12 rootfs 版本" >&2
    exit 1
  fi
  WORK_TMP="$(mktemp -d)"
  trap 'rm -rf "${WORK_TMP}"' EXIT

  echo ">>> 下载基础镜像: ${LXC_BASE}/${LATEST}/rootfs.tar.xz"
  curl -fsSL -o "${WORK_TMP}/base.tar.xz" "${LXC_BASE}/${LATEST}/rootfs.tar.xz"
  mkdir -p "${WORK_TMP}/rootfs"

  unshare -rm bash -s "${WORK_TMP}" "${ABS_OUTPUT}" "${PACKAGES[*]}" <<'UNSHARE_EOF'
set -euo pipefail
WORK_TMP="$1"
ABS_OUTPUT="$2"
PKG_LIST="$3"
ROOTFS="${WORK_TMP}/rootfs"

tar --no-same-owner --exclude='./dev/*' -xf "${WORK_TMP}/base.tar.xz" -C "${ROOTFS}"
mkdir -p "${ROOTFS}/dev" "${ROOTFS}/proc" "${ROOTFS}/sys" "${ROOTFS}/tmp"

mount --rbind /proc "${ROOTFS}/proc"
mount --rbind /dev "${ROOTFS}/dev"
mount -t tmpfs -o mode=1777 tmpfs "${ROOTFS}/tmp"
rm -f "${ROOTFS}/etc/resolv.conf"
cp -L /etc/resolv.conf "${ROOTFS}/etc/resolv.conf" 2>/dev/null || printf 'nameserver 223.5.5.5\nnameserver 119.29.29.29\n' > "${ROOTFS}/etc/resolv.conf"

rm -f "${ROOTFS}/etc/apt/sources.list" "${ROOTFS}/etc/apt/sources.list.d/debian.sources"
cat > "${ROOTFS}/etc/apt/sources.list.d/debian.sources" <<'EOF'
Types: deb
URIs: http://mirrors.tuna.tsinghua.edu.cn/debian
Suites: bookworm bookworm-updates bookworm-backports
Components: main contrib non-free non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg

Types: deb
URIs: http://mirrors.tuna.tsinghua.edu.cn/debian-security
Suites: bookworm-security
Components: main contrib non-free non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
EOF

# 在非特权 user namespace 下禁用 _apt sandbox 降权，避免 chown/setgroups 报错
cat > "${ROOTFS}/etc/apt/apt.conf.d/99-supd-build-nosandbox" <<'EOF'
APT::Sandbox::User "root";
EOF

PATH="/usr/sbin:/sbin:${PATH}"
chroot "${ROOTFS}" /usr/bin/env -i \
  HOME=/root \
  PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
  DEBIAN_FRONTEND=noninteractive \
  /bin/sh -c "
    set -eu
    apt-get update
    apt-get install -y --no-install-recommends ${PKG_LIST}
    sed -i 's|http://mirrors.tuna.tsinghua.edu.cn|https://mirrors.tuna.tsinghua.edu.cn|g' /etc/apt/sources.list.d/debian.sources
    apt-get clean
    rm -rf /var/lib/apt/lists/* /var/cache/apt/archives/*.deb /tmp/* /var/tmp/*
  "

rm -f "${ROOTFS}/etc/apt/apt.conf.d/99-supd-build-nosandbox"
umount -l "${ROOTFS}/tmp" "${ROOTFS}/dev" "${ROOTFS}/proc" 2>/dev/null || true

echo ">>> 打包 RootFS 至 ${ABS_OUTPUT}..."
TMP_OUTPUT="${ABS_OUTPUT}.tmp.$$"
tar --exclude='./dev/*' --exclude='./proc/*' --exclude='./sys/*' --exclude='./tmp/*' \
  -czf "${TMP_OUTPUT}" -C "${ROOTFS}" .
mv -f "${TMP_OUTPUT}" "${ABS_OUTPUT}"
echo ">>> 完成: $(ls -lh "${ABS_OUTPUT}")"
UNSHARE_EOF
  exit 0
fi

echo "错误：当前环境未检测到可用 Docker 或 unshare+curl，无法构建 RootFS。" >&2
exit 1
