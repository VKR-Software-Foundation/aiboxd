#!/usr/bin/env bash
# Orchestrate one clean end-to-end probe run:
# reset sockets/logs, boot Firecracker, poll the serial log (ANSI-stripped) for
# kata-containers.target, attach a tap to the agent log port, run the probe,
# then kill Firecracker.
set -u

# ROOT is derived from this script's own location, so the tree can be checked
# out anywhere. Absolute either way, so every path below keeps its meaning.
ROOT=$(cd -- "$(dirname -- "$(readlink -f -- "${BASH_SOURCE[0]}")")/../.." && pwd)
HOST_ARCH=$(uname -m)
case "$HOST_ARCH" in
  x86_64) FC_ARCH=x86_64 ;;
  aarch64|arm64) FC_ARCH=aarch64 ;;
  *) echo "unsupported host architecture: $HOST_ARCH (supported: x86_64/amd64 and aarch64/arm64)" >&2; exit 1 ;;
esac
FC_VERSION=1.17.0
FC_SERIES=1.17
FC=$ROOT/assets/firecracker-$FC_SERIES/release-v$FC_VERSION-$FC_ARCH/firecracker-v$FC_VERSION-$FC_ARCH
CFG=$ROOT/assets/boot/boot-4-exec.json
SOCK=$ROOT/assets/boot/fc-4.sock
API=$ROOT/assets/boot/fc-4-api.sock
SERIAL=$ROOT/assets/boot/boot-4-exec.log
AGENTLOG=$ROOT/assets/boot/agent-log-4.txt
# The probe binary lives in a directory that exists on any host; TMPDIR is
# honoured when set.
PROBE=${TMPDIR:-/tmp}/agent-probe

kill_fc() {
  if [ -f "$API" ]; then
    pid=$(pgrep -f "api-sock $API" || true)
    if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; sleep 1; fi
  fi
}

echo "== reset =="
kill_fc
rm -f "$API" "$SOCK" "$SERIAL" "$AGENTLOG"

echo "== boot =="
setsid nohup "$FC" --api-sock "$API" --config-file "$CFG" > "$SERIAL" 2>&1 < /dev/null &
FC_PID=$!
echo "firecracker pid=$FC_PID"

echo "== wait for vsock socket =="
for _ in $(seq 1 100); do [ -S "$SOCK" ] && break; sleep 0.1; done
[ -S "$SOCK" ] && echo "socket present" || { echo "NO SOCKET"; kill "$FC_PID"; exit 1; }

echo "== wait for guest target =="
python3 - "$SERIAL" <<'PY'
import re, sys, time
p=sys.argv[1]; deadline=time.time()+45
while time.time()<deadline:
    try: d=open(p,'rb').read().decode('utf-8','replace')
    except FileNotFoundError: d=''
    if 'Reached target kata-containers.target' in re.sub(r'\x1b\[[0-9;]*m','',d):
        print('guest ready'); sys.exit(0)
    time.sleep(0.3)
print('TIMEOUT waiting for guest'); sys.exit(1)
PY
if [ $? -ne 0 ]; then echo "guest never ready"; kill "$FC_PID"; exit 1; fi

echo "== probe =="
"$PROBE" -uds "$SOCK" -log "$AGENTLOG"
rc=$?
echo "PROBE_EXIT=$rc"

echo "== kill firecracker =="
kill "$FC_PID" 2>/dev/null || true
exit $rc
