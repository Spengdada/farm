#!/usr/bin/env bash
# install.sh -- put this Linux box on the farm mesh and install the agent, in one shot.
#
# Run it ON the new machine, as root, from inside the package folder:
#
#     bash install.sh
#
# Install package contents it expects:
#     node.txt  token.txt  farm.toml  farm-linux-amd64  easytier/ (optional)
#
# Idempotent: re-running reinstalls both services and keeps the identity.
set -euo pipefail

PKG="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Defaults for a standalone (non-package) run. The kit ships hub.txt with
# "<url>|<fingerprint>" and overrides these right below.
HUB_URL='https://hub.example.com:8710'
HUB_IP='hub.example.com'
HUB_PORT=8710
FP=''
if [ -f "$PKG/hub.txt" ]; then
  HUB_URL="$(cut -d'|' -f1 "$PKG/hub.txt")"
  FP="$(cut -d'|' -f2 "$PKG/hub.txt")"
  HUB_IP="$(printf '%s' "$HUB_URL" | sed -E 's#^[a-z]+://##; s#[:/].*$##')"
  case "$HUB_URL" in *:*) HUB_PORT="${HUB_URL##*:}" ;; esac
  HUB_PORT="${HUB_PORT%%/*}"
fi
[ -n "$FP" ] || { echo "[install] FAILED: hub.txt is missing or empty - regenerate the package with farm node kit" >&2; exit 1; }

ET_DIR=/opt/easytier
ET_CONF=/etc/easytier/farm.toml
ET_UNIT=/etc/systemd/system/easytier-farm.service
AGENT_BIN=/usr/local/bin/farm
WORK_DIR=/var/lib/farm/work
SVC=farm-agent

step() { printf '\n\033[36m== %s\033[0m\n' "$*"; }
log()  { printf '\033[36m[install]\033[0m %s\n' "$*"; }
ok()   { printf '\033[32m[install] OK: %s\033[0m\n' "$*"; }
die()  { printf '\033[31m[install] FAILED: %s\033[0m\n' "$*" >&2; exit 1; }

install_pkgs() {
  [ "$#" -gt 0 ] || return 0
  log "missing packages: $*, trying to install"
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

# ---------------------------------------------------------------- 0. sanity
step preflight
[ "$(id -u)" -eq 0 ] || die "run as root"
if ! command -v systemctl >/dev/null 2>&1 || [ ! -d /run/systemd/system ]; then
  die "systemd is required (systemctl not found or systemd is not running)"
fi
pkgs=""
add_pkg() { case " $pkgs " in *" $1 "*) ;; *) pkgs="${pkgs:+$pkgs }$1" ;; esac; }
command -v timeout >/dev/null 2>&1 || add_pkg coreutils
command -v install >/dev/null 2>&1 || add_pkg coreutils
command -v sed >/dev/null 2>&1 || add_pkg sed
command -v grep >/dev/null 2>&1 || add_pkg grep
if [ -n "$pkgs" ]; then
  install_pkgs $pkgs || die "failed to auto-install missing packages: $pkgs (install them manually)"
fi
log "environment ok: $(uname -srm) (prebuilt binary, no Go required)"

for f in node.txt token.txt farm.toml farm-linux-amd64 SHA256SUMS; do
  [ -f "$PKG/$f" ] || die "install package is incomplete, missing $f"
done
verify_sha256() {
  vname="$1"
  vsum=""
  while IFS= read -r vline; do
    vgot="${vline%%  *}"
    vfile="${vline#*  }"
    vfile="${vfile#\*}"
    if [ "$vfile" = "$vname" ]; then vsum="$vgot"; break; fi
  done < "$PKG/SHA256SUMS"
  [ -n "$vsum" ] || die "SHA256SUMS has no entry for $vname"
  if command -v sha256sum >/dev/null 2>&1; then
    vreal="$(sha256sum "$PKG/$vname" | cut -d' ' -f1)"
  elif command -v shasum >/dev/null 2>&1; then
    vreal="$(shasum -a 256 "$PKG/$vname" | cut -d' ' -f1)"
  else
    die "sha256sum / shasum not found, cannot verify $vname"
  fi
  [ "$vreal" = "$vsum" ] || die "SHA256 mismatch for $vname (expected $vsum, got $vreal)"
  log "sha256   $vname ok"
}
verify_sha256 farm-linux-amd64
if [ -f "$PKG/easytier/easytier-core" ]; then
  verify_sha256 easytier/easytier-core
fi
NODE="$(tr -d '[:space:]' <"$PKG/node.txt")"
TOKEN="$(tr -d '[:space:]' <"$PKG/token.txt")"
if [ "$TOKEN" = reuse ]; then
  # token.txt says reuse: take the token from the unit already installed on this box.
  # Parsed out of `systemctl show`, never printed.
  TOKEN="$(systemctl show -p ExecStart farm-agent 2>/dev/null | grep -o -- '--token [^ ;"]*' | head -1 | cut -d' ' -f2)"
  [ -n "$TOKEN" ] || die "token.txt says reuse, but there is no farm-agent unit here to read a token from"
  log "token    reused from the existing unit"
fi
[[ "$NODE" =~ ^[A-Za-z0-9_-]{1,32}$ ]] || die "bad node id in node.txt: '$NODE'"
[ -n "$TOKEN" ] || die "token.txt is empty"
log "node     $NODE"
log "package  $PKG"

# ---------------------------------------------------------------- 1. mesh
if [ "${SKIP_MESH:-0}" = 1 ]; then
  step "mesh (skipped: SKIP_MESH=1)"
  log "keeping the EasyTier config already on this box"
  ET_DIR=/opt/easytier
else
step "mesh (EasyTier)"
# -f, not -x: a zip unpacked on Linux has no exec bits (create_system=0), so -x
# would report "missing" for files that are sitting right there. install -m 755
# below sets the mode anyway.
if [ -f "$PKG/easytier/easytier-core" ]; then
  install -d -m 755 "$ET_DIR"
  install -m 755 "$PKG/easytier/easytier-core" "$ET_DIR/"
  # easytier-cli is optional: it only prints the peer list. The slim package leaves
  # it out to save 3 MB, and the mesh itself does not need it.
  if [ -f "$PKG/easytier/easytier-cli" ]; then
    install -m 755 "$PKG/easytier/easytier-cli" "$ET_DIR/"
  else
    log "easytier-cli not shipped (slim package) -- peer list unavailable"
  fi
  log "binaries from package -> $ET_DIR"
elif [ -x "$ET_DIR/easytier-core" ]; then
  log "reusing existing $ET_DIR"
else
  die "no easytier-core: drop one in $PKG/easytier/ or install it to $ET_DIR"
fi
log "version  $("$ET_DIR/easytier-core" -V 2>&1 | head -1)"

install -d -m 700 "$(dirname "$ET_CONF")"
install -m 600 "$PKG/farm.toml" "$ET_CONF"
cat >"$ET_UNIT" <<'UNIT'
[Unit]
Description=EasyTier mesh (farm)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/opt/easytier/easytier-core -c /etc/easytier/farm.toml
Restart=always
RestartSec=5
LimitNOFILE=1048576
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW CAP_NET_BIND_SERVICE
NoNewPrivileges=yes

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable easytier-farm >/dev/null 2>&1
systemctl restart easytier-farm
sleep 3
systemctl is-active --quiet easytier-farm || die "easytier-farm not active; journalctl -u easytier-farm -n 50"
ok "service easytier-farm active"

if systemctl is-active --quiet firewalld; then
  for p in 11010/tcp 11010/udp 11011/tcp; do
    firewall-cmd --permanent --add-port="$p" >/dev/null
  done
  firewall-cmd --reload >/dev/null
  log "firewalld: opened 11010/tcp+udp, 11011/tcp"
fi
fi   # end of: SKIP_MESH

log "waiting for $HUB_IP:$HUB_PORT (up to 120 s)"
up=0
for _ in $(seq 1 60); do
  if timeout 2 bash -c "exec 3<>/dev/tcp/$HUB_IP/$HUB_PORT" 2>/dev/null; then up=1; break; fi
  sleep 2
done
[ "$up" = 1 ] || { [ -x "$ET_DIR/easytier-cli" ] && "$ET_DIR/easytier-cli" peer list 2>&1 | head -10; die "mesh did not come up (outbound UDP/TCP 11010, TCP 11011?)"; }
ok "hub reachable"

if command -v ip >/dev/null 2>&1; then
  ip -4 addr show | grep -E 'inet 10\.144\.' || log "(no 10.144 address yet)"
fi
[ -x "$ET_DIR/easytier-cli" ] && "$ET_DIR/easytier-cli" peer list 2>&1 | head -20 || true

# ---------------------------------------------------------------- 2. agent
if [ "${MESH_ONLY:-0}" = 1 ]; then
  step "mesh only -- agent left alone"
  printf '\n  Mesh is configured. Nothing was done to farm-agent.\n\n'
  exit 0
fi

step "agent (farm)"
install -d -m 750 "$WORK_DIR"
install -m 755 "$PKG/farm-linux-amd64" "$AGENT_BIN"
log "installed $AGENT_BIN ($("$AGENT_BIN" version 2>&1 | head -1))"

"$AGENT_BIN" agent --hub "$HUB_URL" --node "$NODE" --token "$TOKEN" \
  --workdir "$WORK_DIR" --fp "$FP" --service uninstall >/dev/null 2>&1 || true
"$AGENT_BIN" agent --hub "$HUB_URL" --node "$NODE" --token "$TOKEN" \
  --workdir "$WORK_DIR" --fp "$FP" --service install
systemctl enable "$SVC" >/dev/null 2>&1 || true
systemctl restart "$SVC" || true

for _ in $(seq 1 30); do
  systemctl is-active --quiet "$SVC" && break
  sleep 1
done
systemctl is-active --quiet "$SVC" || die "$SVC not active; journalctl -u $SVC -n 50"
ok "service $SVC active"

# ---------------------------------------------------------------- 3. wrap up
step done
cat <<EOF

  $NODE is on the mesh and the agent is up.

  On the control box:
      farm ls --specs
      farm run --node $NODE "echo ok"

  This folder still holds token.txt. Delete it once the node shows ONLINE.

EOF
