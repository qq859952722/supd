#!/usr/bin/env bash
# 构建 supd 虚拟系统 Debian 12 (bookworm) Slim RootFS 压缩包：
# - APT 源替换为清华 TUNA 镜像源（mirrors.tuna.tsinghua.edu.cn）
# - 默认使用 mini 精简包集（仅保留 ca-certificates、curl、xz-utils、jq、unzip、procps，
#   复用底包自带的 bash/tar/gzip/coreutils/apt，并剔除 doc/man/info/locale 等冗余文件）
# - 也支持 standard 包集（完整网络与诊断工具）
# - 根据输出扩展名自动使用 gzip (.tar.gz/.tgz) 或 xz (.tar.xz/.txz) 极限压缩
#
# 用法：
#   ./scripts/build-debian-slim-rootfs.sh <output.tar.gz|output.tar.xz> [amd64|arm64] [mini|standard]
set -euo pipefail

OUTPUT="${1:-dist/supd-rootfs-debian12-slim-mini-amd64.tar.gz}"
ARCH="${2:-$(dpkg --print-architecture 2>/dev/null || echo amd64)}"
PROFILE="${3:-mini}"

case "${PROFILE}" in
  mini)
    PACKAGES=(
      ca-certificates
      curl
      xz-utils
      jq
      unzip
      procps
    )
    ;;
  standard)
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
    ;;
  *)
    echo "错误：未知 profile '${PROFILE}'，仅支持 mini 或 standard" >&2
    exit 1
    ;;
esac

compress_tar_stream() {
  local out_path="$1"
  case "${out_path}" in
    *.tar.xz|*.txz)
      xz -T0 -9e -c
      ;;
    *.tar.gz|*.tgz)
      gzip -9 -c
      ;;
    *.tar)
      cat
      ;;
    *)
      echo "错误：不支持的输出扩展名 ${out_path}（仅支持 .tar.gz/.tgz/.tar.xz/.txz/.tar）" >&2
      return 1
      ;;
  esac
}

mkdir -p "$(dirname "${OUTPUT}")"
ABS_OUTPUT="$(cd "$(dirname "${OUTPUT}")" && pwd)/$(basename "${OUTPUT}")"

# 在具备 Docker 的环境（如 GitHub Actions CI）中使用官方 debian:bookworm-slim 镜像构建
if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
  echo ">>> 使用 Docker (debian:bookworm-slim, linux/${ARCH}, profile=${PROFILE}) 构建 RootFS..."
  CID="$(docker create --platform "linux/${ARCH}" debian:bookworm-slim /bin/sh -c "
    set -eu
    export DEBIAN_FRONTEND=noninteractive

    # 精简策略：安装及后续 apt install 不写入文档、man、info 与非必要 locale
    cat > /etc/dpkg/dpkg.cfg.d/01-supd-slim <<'EOF'
path-exclude=/usr/share/doc/*
path-exclude=/usr/share/man/*
path-exclude=/usr/share/info/*
path-exclude=/usr/share/lintian/*
path-exclude=/usr/share/linda/*
path-exclude=/usr/share/groff/*
path-exclude=/usr/share/locale/*
path-include=/usr/share/locale/locale.alias
EOF

    # 先通过清华 HTTP 源安装 ca-certificates 与目标工具，再切换为 HTTPS 清华 TUNA 源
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

    # 深度清理缓存、残余文档、locale 与临时日志，尽量减小 RootFS 体积
    apt-get clean
    rm -rf \
      /var/lib/apt/lists/* \
      /var/cache/apt/archives/*.deb \
      /var/cache/apt/*.bin \
      /var/cache/debconf/*-old \
      /var/cache/ldconfig/aux-cache \
      /var/log/*.log \
      /var/log/apt/* \
      /var/log/dpkg.log \
      /usr/share/doc/* \
      /usr/share/man/* \
      /usr/share/info/* \
      /usr/share/lintian/* \
      /usr/share/linda/* \
      /usr/share/groff/* \
      /tmp/* /var/tmp/*
    find /usr/share/locale -mindepth 1 -maxdepth 1 ! -name 'locale.alias' -exec rm -rf {} + 2>/dev/null || true
  ")"
  trap 'docker rm -f "${CID}" >/dev/null 2>&1 || true' EXIT

  docker start -a "${CID}"
  echo ">>> 导出 RootFS 至 ${ABS_OUTPUT}..."
  TMP_OUTPUT="${ABS_OUTPUT}.tmp.$$"
  trap 'rm -f "${TMP_OUTPUT}"; docker rm -f "${CID}" >/dev/null 2>&1 || true' EXIT
  docker export "${CID}" | compress_tar_stream "${ABS_OUTPUT}" > "${TMP_OUTPUT}"
  mv -f "${TMP_OUTPUT}" "${ABS_OUTPUT}"
  echo ">>> 完成: $(ls -lh "${ABS_OUTPUT}")"
  exit 0
fi

# 无 Docker 环境回退：使用清华 TUNA LXC Debian 12 rootfs + unshare -rm 组装
# 注意：LXC default 镜像体积显著大于 Docker debian:bookworm-slim，生产发布建议在 Docker/CI 中构建
if command -v unshare >/dev/null 2>&1 && command -v curl >/dev/null 2>&1; then
  echo ">>> 未检测到 Docker，回退使用清华 TUNA Debian 12 rootfs + unshare -rm 构建 (${ARCH}, profile=${PROFILE})..."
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
  echo ">>> 校验 SHA256SUMS..."
  if curl -fsSL -o "${WORK_TMP}/SHA256SUMS" "${LXC_BASE}/${LATEST}/SHA256SUMS"; then
    EXPECTED_SHA="$(awk '$2 == "rootfs.tar.xz" || $2 == "./rootfs.tar.xz" {print $1; exit}' "${WORK_TMP}/SHA256SUMS")"
    if [ -z "${EXPECTED_SHA}" ]; then
      echo "错误：SHA256SUMS 中未找到 rootfs.tar.xz 条目" >&2
      exit 1
    fi
    ACTUAL_SHA="$(sha256sum "${WORK_TMP}/base.tar.xz" | awk '{print $1}')"
    if [ "${ACTUAL_SHA}" != "${EXPECTED_SHA}" ]; then
      echo "错误：rootfs.tar.xz SHA256 校验失败 (expected=${EXPECTED_SHA}, actual=${ACTUAL_SHA})" >&2
      exit 1
    fi
    echo ">>> SHA256 校验通过: ${ACTUAL_SHA}"
  else
    echo "错误：无法下载 ${LXC_BASE}/${LATEST}/SHA256SUMS，中止构建以防止未校验镜像" >&2
    exit 1
  fi
  mkdir -p "${WORK_TMP}/rootfs"

  unshare -rm bash -s "${WORK_TMP}" "${PACKAGES[*]}" <<'UNSHARE_EOF'
set -euo pipefail
WORK_TMP="$1"
PKG_LIST="$2"
ROOTFS="${WORK_TMP}/rootfs"

tar --no-same-owner --exclude='./dev/*' -xf "${WORK_TMP}/base.tar.xz" -C "${ROOTFS}"
mkdir -p "${ROOTFS}/dev" "${ROOTFS}/proc" "${ROOTFS}/sys" "${ROOTFS}/tmp"

mount --rbind /proc "${ROOTFS}/proc"
mount --rbind /dev "${ROOTFS}/dev"
mount -t tmpfs -o mode=1777 tmpfs "${ROOTFS}/tmp"
rm -f "${ROOTFS}/etc/resolv.conf"
cp -L /etc/resolv.conf "${ROOTFS}/etc/resolv.conf" 2>/dev/null || printf 'nameserver 223.5.5.5\nnameserver 119.29.29.29\n' > "${ROOTFS}/etc/resolv.conf"

mkdir -p "${ROOTFS}/etc/dpkg/dpkg.cfg.d"
cat > "${ROOTFS}/etc/dpkg/dpkg.cfg.d/01-supd-slim" <<'EOF'
path-exclude=/usr/share/doc/*
path-exclude=/usr/share/man/*
path-exclude=/usr/share/info/*
path-exclude=/usr/share/lintian/*
path-exclude=/usr/share/linda/*
path-exclude=/usr/share/groff/*
path-exclude=/usr/share/locale/*
path-include=/usr/share/locale/locale.alias
EOF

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
    rm -rf \
      /var/lib/apt/lists/* \
      /var/cache/apt/archives/*.deb \
      /var/cache/apt/*.bin \
      /var/cache/debconf/*-old \
      /var/cache/ldconfig/aux-cache \
      /var/log/*.log \
      /var/log/apt/* \
      /var/log/dpkg.log \
      /usr/share/doc/* \
      /usr/share/man/* \
      /usr/share/info/* \
      /usr/share/lintian/* \
      /usr/share/linda/* \
      /usr/share/groff/* \
      /tmp/* /var/tmp/*
    find /usr/share/locale -mindepth 1 -maxdepth 1 ! -name 'locale.alias' -exec rm -rf {} + 2>/dev/null || true
  "

rm -f "${ROOTFS}/etc/apt/apt.conf.d/99-supd-build-nosandbox"
umount -l "${ROOTFS}/tmp" "${ROOTFS}/dev" "${ROOTFS}/proc" 2>/dev/null || true
UNSHARE_EOF

  echo ">>> 打包 RootFS 至 ${ABS_OUTPUT}..."
  TMP_OUTPUT="${ABS_OUTPUT}.tmp.$$"
  trap 'rm -f "${TMP_OUTPUT}"; rm -rf "${WORK_TMP}"' EXIT
  tar --exclude='./dev/*' --exclude='./proc/*' --exclude='./sys/*' --exclude='./tmp/*' \
    -cf - -C "${WORK_TMP}/rootfs" . | compress_tar_stream "${ABS_OUTPUT}" > "${TMP_OUTPUT}"
  mv -f "${TMP_OUTPUT}" "${ABS_OUTPUT}"
  echo ">>> 完成: $(ls -lh "${ABS_OUTPUT}")"
  exit 0
fi

echo "错误：当前环境未检测到可用 Docker 或 unshare+curl，无法构建 RootFS。" >&2
exit 1
