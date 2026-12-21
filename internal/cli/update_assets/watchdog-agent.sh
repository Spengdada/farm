#!/bin/bash
# Independent watchdog for a Linux agent update. Launched by systemd-run as its own
# transient unit before the deploy script. If deploy started but did not finish within
# TIMEOUT seconds, restore the backup binary and restart the service.
set -u
DST=${1:?usage: watchdog-agent.sh <dst> <bak> <status> [timeout]}
BAK=${2:?}
STATUS=${3:?}
TIMEOUT=${4:-45}

sleep "$TIMEOUT"
content="$(cat "$STATUS" 2>/dev/null || true)"
case "$content" in
  ok*|"rolled back"*) exit 0 ;;
esac
printf '%s\n' "$content" | grep -qE '^(start|fail)' || exit 0
[ -f "$BAK" ] || { echo "watchdog: backup missing $(date -Is)" > "$STATUS"; exit 1; }
cp -f "$BAK" "$DST" || { echo "watchdog: copy failed $(date -Is)" > "$STATUS"; exit 1; }
systemctl --no-block restart farm-agent
echo "watchdog rolled back $(date -Is)" > "$STATUS"
