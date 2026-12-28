#!/usr/bin/env bash
# 构建 supd 虚拟系统 Wolfi (glibc + apk) 极简 RootFS 压缩包：
# - 基于 cgr.dev/chainguard/wolfi-base（原生 glibc + apk 包管理 + BusyBox，体积仅 ~10-15 MB）
# - 预装 ca-certificates、curl、xz、jq、bash
# - 根据输出扩展名自动使用 gzip (.tar.gz/.tgz) 或 xz (.tar.xz/.txz) 压缩
#
# 用法：
#   ./scripts/build-wolfi-rootfs.sh <output.tar.gz|output.tar.xz> [amd64|arm64]
set -euo pipefail

OUTPUT="${1:-dist/supd-rootfs-wolfi-glibc-amd64.tar.xz}"
ARCH="${2:-$(dpkg --print-architecture 2>/dev/null || echo amd64)}"
# Wolfi 为滚动发行版，默认使用 :latest 避免硬编码过期 digest 导致 apk 签名失效；
# 如需可复现构建，可通过 WOLFI_BASE_IMAGE 环境变量覆盖为指定 digest。
WOLFI_BASE_IMAGE="${WOLFI_BASE_IMAGE:-cgr.dev/chainguard/wolfi-base:latest}"

if ! command -v docker >/dev/null 2>&1 || ! docker info >/dev/null 2>&1; then
  echo "错误：构建 Wolfi RootFS 需要可用的 Docker 环境。" >&2
  exit 1
fi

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

echo ">>> 使用 Docker (${WOLFI_BASE_IMAGE}, linux/${ARCH}) 构建 Wolfi glibc RootFS..."
CID="$(docker create --platform "linux/${ARCH}" "${WOLFI_BASE_IMAGE}" /bin/sh -c "
  set -eu
  apk update
  apk add --no-cache ca-certificates-bundle curl xz jq bash
  rm -rf /var/cache/apk/* /tmp/* /var/tmp/*
")"
trap 'docker rm -f "${CID}" >/dev/null 2>&1 || true' EXIT

docker start -a "${CID}"
echo ">>> 导出 RootFS 至 ${ABS_OUTPUT}..."
TMP_OUTPUT="${ABS_OUTPUT}.tmp.$$"
trap 'rm -f "${TMP_OUTPUT}"; docker rm -f "${CID}" >/dev/null 2>&1 || true' EXIT
docker export "${CID}" | compress_tar_stream "${ABS_OUTPUT}" > "${TMP_OUTPUT}"
mv -f "${TMP_OUTPUT}" "${ABS_OUTPUT}"
echo ">>> 完成: $(ls -lh "${ABS_OUTPUT}")"
