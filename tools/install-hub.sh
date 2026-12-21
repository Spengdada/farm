#!/usr/bin/env bash
# farm hub 一键安装：从 GitHub Release 下载二进制 → 校验 → 固定公网 IP 自检 →
# 初始化配置/证书 → 注册 systemd 服务 → 启动。不需要 git，也不需要源码。
#
# 用法：
#   curl -fsSL https://github.com/Spengdada/farm/releases/latest/download/install-hub.sh | sudo bash
#   sudo bash install-hub.sh /path/to/farm-linux-amd64
#   sudo bash install-hub.sh https://example.com/farm-linux-amd64
#
# 可选环境变量：
#   FARM_DIR      state 目录，默认 /var/lib/farm
#   FARM_LISTEN   监听地址，默认 0.0.0.0:8710
#   FARM_FORCE    1 = 覆盖已有配置（会换掉管理员令牌）
#   FARM_ALLOW_DYNAMIC_IP  1 = 固定公网 IP 自检不通过也继续（确认地址不会变时）
#   FARM_PUBLIC_URL   下发给设备的 hub 地址，如 https://1.2.3.4:8710
#   FARM_MESH_SECRET   EasyTier 网络密钥（要出安装包就填）
#   FARM_MESH_NAME     网络名，默认 farm
#   FARM_PEER      EasyTier peer，分号分隔多个
#   FARM_SKIP_VERIFY   1 = 自定义来源没有 SHA256SUMS 时显式跳过校验
set -euo pipefail

say() { printf '[farm] %s\n' "$*"; }
die() { printf '[farm] ERROR: %s\n' "$*" >&2; exit 1; }

install_pkgs() {
  [ "$#" -gt 0 ] || return 0
  say "缺少依赖：$*，尝试自动安装"
  if command -v apt-get >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get update -qq || return 1
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$@" || return 1
  elif command -v dnf >/dev/null 2>&1; then
    dnf install -y "$@" || return 1
  elif command -v yum >/dev/null 2>&1; then
    yum install -y "$@" || return 1
  elif command -v apk >/dev/null 2>&1; then
    apk add --no-cache "$@" || return 1
  elif command -v zypper >/dev/null 2>&1; then
    zypper --non-interactive install "$@" || return 1
  else
    return 1
  fi
}

preflight() {
  [ "$(id -u)" -eq 0 ] || die "需要 root：sudo bash install-hub.sh"
  local pkgs=""
  add_pkg() { case " $pkgs " in *" $1 "*) ;; *) pkgs="${pkgs:+$pkgs }$1" ;; esac; }
  command -v curl >/dev/null 2>&1 || add_pkg curl
  command -v awk >/dev/null 2>&1 || add_pkg gawk
  command -v install >/dev/null 2>&1 || add_pkg coreutils
  if ! command -v sha256sum >/dev/null 2>&1 && ! command -v shasum >/dev/null 2>&1; then
    add_pkg coreutils
  fi
  if [ -n "$pkgs" ]; then
    install_pkgs $pkgs || die "自动安装依赖失败，请手动安装：$pkgs"
  fi
  if ! command -v systemctl >/dev/null 2>&1 || [ ! -d /run/systemd/system ]; then
    die "需要 systemd（未检测到运行中的 systemd）；请在常规 Linux 主机上安装，或手工前台运行 farm hub"
  fi
  say "环境检查通过：$(uname -srm)（预编译二进制，不需要 Go）"
}

preflight

arch=$(uname -m)
case "$arch" in
  aarch64|arm64) arch=arm64 ;;
  x86_64|amd64) arch=amd64 ;;
  *) echo "不支持的架构: $arch" >&2; exit 1 ;;
esac

# 不传参数时直接从 GitHub Release 取当前架构的二进制（不依赖 git / 源码）。
BASE=${FARM_BASE_URL:-https://github.com/Spengdada/farm/releases/latest/download}
BASE=${BASE%/}
SRC=${1:-$BASE/farm-linux-$arch}
DIR=${FARM_DIR:-/var/lib/farm}
LISTEN=${FARM_LISTEN:-0.0.0.0:8710}
SKIP_VERIFY=${FARM_SKIP_VERIFY:-0}
BIN=/usr/local/bin/farm
BIN_NAME=farm-linux-$arch
TMP=$(mktemp)
SUMS=$(mktemp)

cleanup() { rm -f "$TMP" "$SUMS"; }
trap cleanup EXIT

case "$SRC" in
  http://*|https://*)
    echo "[1/4] 下载 $SRC"
    curl -fsSL --retry 3 --connect-timeout 10 "$SRC" -o "$TMP"
    if [ "$SRC" = "$BASE/$BIN_NAME" ]; then
      if [ "$SKIP_VERIFY" = "1" ]; then
        echo "      已显式设置 FARM_SKIP_VERIFY=1，跳过 SHA256 校验"
      else
        if ! curl -fsSL --retry 3 --connect-timeout 10 "$BASE/SHA256SUMS" -o "$SUMS"; then
          echo "无法下载 SHA256SUMS，拒绝安装未校验的二进制（自定义来源可显式设 FARM_SKIP_VERIFY=1）" >&2
          exit 1
        fi
        want=$(awk -v n="$BIN_NAME" '$2 == n || $2 == "*" n {print $1; exit}' "$SUMS")
        if [ -z "$want" ]; then
          echo "SHA256SUMS 中没有 $BIN_NAME，拒绝安装" >&2
          exit 1
        fi
        got=""
        if command -v sha256sum >/dev/null 2>&1; then
          got=$(sha256sum "$TMP" | awk '{print $1}')
        elif command -v shasum >/dev/null 2>&1; then
          got=$(shasum -a 256 "$TMP" | awk '{print $1}')
        else
          echo "缺少 sha256sum / shasum，无法校验二进制" >&2
          exit 1
        fi
        if [ "$got" != "$want" ]; then
          echo "SHA256 校验失败：期望 $want，实际 $got" >&2
          exit 1
        fi
        echo "       SHA256 校验通过"
      fi
    elif [ "$SKIP_VERIFY" != "1" ]; then
      echo "      自定义二进制来源，跳过 SHA256SUMS 校验（设 FARM_SKIP_VERIFY=1 可静默）" >&2
    fi
    ;;
  *)
    echo "[1/4] 读取 $SRC"
    cp -f "$SRC" "$TMP"
    ;;
esac
chmod 0755 "$TMP"
"$TMP" version

echo "[2/4] 安装到 $BIN（旧版本备份为 $BIN.prev）"
[ -f "$BIN" ] && cp -f "$BIN" "$BIN.prev"
install -m 0755 "$TMP" "$BIN"

echo "[3/4] 初始化 state（$DIR）"
FORCE=""
[ "${FARM_FORCE:-0}" = "1" ] && FORCE="--force"
ALLOW_IP=""
[ "${FARM_ALLOW_DYNAMIC_IP:-0}" = "1" ] && ALLOW_IP="--allow-dynamic-ip"
# 已初始化过就跳过，避免覆盖令牌/证书；配置存在时 init 会自己报错退出。
if [ -f "$DIR/nodes.yaml" ] && [ -z "$FORCE" ]; then
  echo "      已存在 $DIR/nodes.yaml，跳过初始化（要重来设 FARM_FORCE=1）"
else
  INIT_ARGS=(hub init --dir "$DIR" --listen "$LISTEN")
  if [ -n "$FORCE" ]; then INIT_ARGS+=(--force); fi
  if [ -n "$ALLOW_IP" ]; then INIT_ARGS+=(--allow-dynamic-ip); fi
  if [ -n "${FARM_PUBLIC_URL:-}" ]; then
    INIT_ARGS+=(--public-url "$FARM_PUBLIC_URL")
  fi
  if [ -n "${FARM_MESH_SECRET:-}" ]; then
    INIT_ARGS+=(--mesh-secret "$FARM_MESH_SECRET" --mesh-name "${FARM_MESH_NAME:-farm}")
    if [ -n "${FARM_PEER:-}" ]; then
      IFS=';' read -ra _peers <<< "$FARM_PEER"
      for p in "${_peers[@]}"; do
        if [ -n "$p" ]; then INIT_ARGS+=(--peer "$p"); fi
      done
    fi
  fi
  "$BIN" "${INIT_ARGS[@]}"
fi

echo "[4/4] 注册并启动 systemd 服务 farm-hub"
"$BIN" hub --config "$DIR/nodes.yaml" --service install
"$BIN" hub --config "$DIR/nodes.yaml" --service start
sleep 2
systemctl --no-pager --lines=0 status farm-hub || true

cat <<EOF

完成。验证：
  curl -k https://127.0.0.1:8710/v1/healthz
  systemctl status farm-hub

管理员令牌只在初始化时打印一次；丢了就编辑 $DIR/nodes.yaml 换 admin_token。
EOF
