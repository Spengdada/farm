#!/bin/bash
# 升级 / 首装 hub 二进制。由 systemd-run 拉起，起不来自动整套回滚。
# 用法: deploy-hub.sh <新二进制> [健康检查地址]
#   健康检查默认探本机 127.0.0.1；在别的机器上要传那台的地址，
#   否则「备 hub 起没起来」会被主 hub 的 OK 掩盖。
#
# 环境变量:
#   PRE_START=<脚本>  换完二进制、启动 hub 之前执行的一次性配置迁移；失败同样回滚。
#
# 回滚会同时还原 nodes.yaml / token.key / farm.db —— 新版本首次 Save 会把明文令牌
# 转成 token_enc，只回滚二进制的话旧版本读不到令牌，整队会认证失败。
set -u
SRC=${1:?用法: deploy-hub.sh <新二进制> [健康检查地址]}
HEALTH=${2:-https://127.0.0.1:8710/v1/healthz}
DST=/usr/local/bin/farm
BAK=/usr/local/bin/farm.prev
DB=/var/lib/farm/farm.db
CFG=/var/lib/farm/nodes.yaml
KEY=/var/lib/farm/token.key
STATUS=/var/lib/farm/work/deploy-hub-status.txt
BK=/var/lib/farm/upgrade-$(date +%Y%m%d-%H%M%S)

rollback() {
  cp -f "$BAK" "$DST"
  if [ -f "$BK/nodes.yaml" ]; then cp -f "$BK/nodes.yaml" "$CFG"; fi
  if [ -f "$BK/token.key" ]; then cp -f "$BK/token.key" "$KEY"; fi
  if [ -f "$BK/farm.db" ]; then
    cp -f "$BK/farm.db" "$DB"
    rm -f "$DB-wal" "$DB-shm"
  fi
  systemctl restart farm-hub
  echo "hub 起不来，已回滚 $(date -Is)（备份 $BK）" > "$STATUS"
  exit 1
}

sleep 2
systemctl stop farm-hub
sleep 1
mkdir -p "$BK"
chmod 0700 "$BK"
# 停机后备份：配置、密钥、库必须是一套；少了 token.key，回滚后的旧库解不开。
[ -f "$CFG" ] && cp -f "$CFG" "$BK/nodes.yaml" 2>/dev/null
[ -f "$KEY" ] && cp -f "$KEY" "$BK/token.key" 2>/dev/null
[ -f "$DB" ] && cp -f "$DB" "$BK/farm.db" 2>/dev/null
chmod 0600 "$BK"/* 2>/dev/null

cp -f "$DST" "$BAK"
cp -f "$SRC" "$DST.new"
chmod 0755 "$DST.new"
mv -f "$DST.new" "$DST"

if [ -n "${PRE_START:-}" ] && [ -f "$PRE_START" ]; then
  bash "$PRE_START" || rollback
fi

systemctl start farm-hub

for _ in $(seq 1 20); do
  sleep 2
  if curl -sk -m 3 "$HEALTH" | grep -q '"ok":true'; then
    echo "hub ok $(date -Is)（备份 $BK）" > "$STATUS"
    rm -f "$SRC"
    exit 0
  fi
done

rollback
