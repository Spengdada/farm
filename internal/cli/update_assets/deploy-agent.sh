#!/bin/bash
# 由 systemd-run 拉起的独立 transient unit 执行，不在 farm-agent 的 cgroup 里，
# 所以重启 agent 不会把自己一起收掉。
#
# 换二进制用「先写新文件再 rename」而不是 install 直接覆盖：目标文件可能正在被执行
# （hub 和 agent 是同一个 /usr/local/bin/farm），原地覆盖会 ETXTBSY，rename 不会。
set -u
SRC=${1:?用法: deploy-agent.sh <新二进制> [目标路径] [状态文件]}
DST=${2:-/usr/local/bin/farm}
STATUS=${3:-/var/lib/farm/work/deploy-status.txt}
BAK="$DST.prev"
BAK_TMP="$BAK.tmp"

# Drop any backup left by an earlier update before this run can fail or time out.
rm -f "$BAK" "$BAK_TMP"
if ! cp -f "$DST" "$BAK_TMP" || ! mv -f "$BAK_TMP" "$BAK"; then
  rm -f "$BAK_TMP"
  echo "fail: backup failed $(date -Is)" > "$STATUS"
  exit 1
fi
echo "start $(date -Is)" > "$STATUS"
# 支持 .gz：跨公网推 13MB 很贵，压完 5MB 省一半时间，解压放本机做。
if [ "${SRC%.gz}" != "$SRC" ]; then
  gunzip -c "$SRC" > "$DST.new" || { echo "解压失败 $(date -Is)" > "$STATUS"; exit 1; }
else
  cp -f "$SRC" "$DST.new"
fi
chmod 0755 "$DST.new"
mv -f "$DST.new" "$DST"

# --no-block: never let a hanging systemctl hold the update open. The watchdog is
# already armed independently, and this poll caps the normal handoff at ~20s.
systemctl --no-block restart farm-agent
active=0
for _ in $(seq 1 40); do
  if systemctl is-active --quiet farm-agent; then active=1; break; fi
  sleep 0.5
done

if [ "$active" = 1 ]; then
  echo "ok $(date -Is)" > "$STATUS"
  rm -f "$SRC"
  exit 0
fi

cp -f "$BAK" "$DST"
systemctl --no-block restart farm-agent
for _ in $(seq 1 40); do
  systemctl is-active --quiet farm-agent && break
  sleep 0.5
done
echo "rolled back: agent did not become active $(date -Is)" > "$STATUS"
exit 1
