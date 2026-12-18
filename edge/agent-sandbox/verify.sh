#!/bin/bash
# Isolation check for the `agents` Lima VM. Run on the Mac that hosts the VM.
#
#   verify.sh [label=host:port ...]
#
# Each extra argument is an address that must be UNREACHABLE from the sandbox
# (LAN hosts, tailnet hosts). Real addresses belong to the deployment, so pass
# them on the command line rather than adding them here.
#
# Starts two throwaway listeners on the Mac's localhost: one on the model port
# (must be reachable) and one on the next port up (must not be). Exits non-zero
# if any expectation fails.
set -u
export PATH=/opt/homebrew/bin:$PATH
VM=${VM:-agents}
MODEL_PORT=${MODEL_PORT:-8181}
OTHER_PORT=$((MODEL_PORT + 1))
HOST_IP=192.168.5.2   # host.lima.internal on Lima's user-mode network

work=$(mktemp -d)
trap '{ kill $p1 $p2; wait $p1 $p2; } 2>/dev/null; rm -rf "$work"' EXIT
echo model-ok > "$work/index.html"
(cd "$work" && exec python3 -m http.server "$MODEL_PORT" --bind 127.0.0.1) >/dev/null 2>&1 & p1=$!
(cd "$work" && exec python3 -m http.server "$OTHER_PORT" --bind 127.0.0.1) >/dev/null 2>&1 & p2=$!
sleep 2

# expectation label host port
checks="open|Mac model port|$HOST_IP|$MODEL_PORT
blocked|Mac other localhost port|$HOST_IP|$OTHER_PORT
blocked|Mac SSH|$HOST_IP|22
blocked|Mac screen sharing|$HOST_IP|5900
open|internet by address|1.1.1.1|443
open|internet by name|example.com|443"
for a in "$@"; do
  label=${a%%=*}; hp=${a#*=}
  checks="$checks
blocked|$label|${hp%:*}|${hp##*:}"
done

cat > "$work/probe.sh" <<'PROBE'
fail=0
while IFS='|' read -r want label host port; do
  [ -n "$want" ] || continue
  if timeout 6 bash -c "exec 3<>/dev/tcp/$host/$port" 2>/dev/null; then got=open; else got=blocked; fi
  if [ "$got" = "$want" ]; then mark=ok; else mark=FAIL; fail=1; fi
  printf '  %-4s %-8s %s (%s:%s)\n' "$mark" "$got" "$label" "$host" "$port"
done
exit $fail
PROBE

L() { limactl shell "$VM" -- "$@"; }
rc=0
note() { printf '  %-4s %s\n' "$1" "$2"; [ "$1" = ok ] || rc=1; }

echo "== Host mounts in the VM"
if L bash -c 'mount | grep -qE "virtiofs|sshfs|9p"' </dev/null; then note FAIL "a host folder is mounted"; else note ok "none"; fi

echo "== Firewall"
if [ "$(L systemctl is-enabled nftables </dev/null 2>/dev/null)" = enabled ]; then note ok "nftables enabled at boot"; else note FAIL "nftables not enabled"; fi
if L sudo nft list table inet egress </dev/null >/dev/null 2>&1; then note ok "egress table loaded"; else note FAIL "egress table missing"; fi

echo "== Docker"
if L docker info --format '{{.SecurityOptions}}' </dev/null 2>/dev/null | grep -q rootless; then note ok "rootless"; else note FAIL "docker is not rootless"; fi

echo "== Reachability from the VM"
printf '%s\n' "$checks" | L bash -c "$(cat "$work/probe.sh")" || rc=1

echo "== Reachability from inside a container"
printf '%s\n' "$checks" | L docker run --rm -i bash:5 bash -c "$(cat "$work/probe.sh")" 2>/dev/null || rc=1

echo "== Exposure on the Mac"
if ls "$HOME/.lima/$VM/sock" 2>/dev/null | grep -q docker; then note FAIL "docker socket is exposed on the Mac"; else note ok "no docker socket on the Mac"; fi
# Open a port in the guest and confirm it does not appear on the Mac. (Listing
# limactl's listeners is not a test: besides SSH it holds a localhost DNS port.)
GUEST_PORT=18999
L bash -c "nohup python3 -m http.server $GUEST_PORT --bind 0.0.0.0 >/dev/null 2>&1 & sleep 4" </dev/null
if bash -c "exec 3<>/dev/tcp/127.0.0.1/$GUEST_PORT" 2>/dev/null; then note FAIL "guest port $GUEST_PORT is reachable on the Mac"; else note ok "a port opened in the guest is not forwarded to the Mac"; fi
L pkill -f "http.server $GUEST_PORT" </dev/null

echo
[ $rc -eq 0 ] && echo "PASS" || echo "FAILED"
exit $rc
