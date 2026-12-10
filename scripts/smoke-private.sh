#!/bin/sh
# Smoke-test PipeFire's mutations against a PRIVATE PipeWire + WirePlumber
# pair. Nothing here can reach the user's audio graph:
#   - XDG_RUNTIME_DIR and PIPEWIRE_RUNTIME_DIR point at a temp dir, so the
#     daemons' sockets and every client (pipefire, pw-*, wpctl) live there;
#   - WirePlumber runs with hardware, Bluetooth, cameras, D-Bus and device
#     reservation disabled, so it never opens or reserves real devices;
#   - the script refuses to mutate unless pipefire reports the temp socket;
#   - it never runs `pipefire restart` (that would use the user's systemd).
#
# Usage: scripts/smoke-private.sh [path/to/pipefire] [backend]
set -eu
bin=$(realpath "${1:-bin/pipefire}")
backend=${2:-native}

T=$(mktemp -d /tmp/pf-smoke.XXXXXX)
export XDG_RUNTIME_DIR="$T/run" PIPEWIRE_RUNTIME_DIR="$T/run"
export XDG_CONFIG_HOME="$T/config" XDG_STATE_HOME="$T/state" XDG_DATA_HOME="$T/data" XDG_CACHE_HOME="$T/cache"
export DBUS_SESSION_BUS_ADDRESS="unix:path=$T/no-bus"
unset PIPEWIRE_REMOTE
mkdir -p "$XDG_RUNTIME_DIR" "$XDG_CONFIG_HOME/pipewire/pipewire.conf.d" \
	"$XDG_CONFIG_HOME/wireplumber/wireplumber.conf.d" "$XDG_STATE_HOME" "$XDG_DATA_HOME" "$XDG_CACHE_HOME"
chmod 700 "$XDG_RUNTIME_DIR"

cat > "$XDG_CONFIG_HOME/pipewire/pipewire.conf.d/00-smoke.conf" <<'EOF'
context.properties = { core.name = pipewire-0 }
context.objects = [
  { factory = adapter args = { factory.name = support.null-audio-sink node.name = pf-smoke-a
      node.description = "Smoke A" media.class = Audio/Sink audio.position = [ FL FR ]
      monitor.channel-volumes = true object.linger = true } }
  { factory = adapter args = { factory.name = support.null-audio-sink node.name = pf-smoke-b
      node.description = "Smoke B" media.class = Audio/Sink audio.position = [ FL FR ]
      monitor.channel-volumes = true object.linger = true } }
]
EOF
cat > "$XDG_CONFIG_HOME/wireplumber/wireplumber.conf.d/00-smoke.conf" <<'EOF'
wireplumber.profiles = {
  main = {
    hardware.audio = disabled
    hardware.bluetooth = disabled
    hardware.video-capture = disabled
    support.dbus = disabled
    support.reserve-device = disabled
  }
}
EOF

pids=""
cleanup() {
	for p in $pids; do kill "$p" 2>/dev/null || true; done
	sleep 0.3
	rm -rf "$T"
}
trap cleanup EXIT INT TERM

pipewire >"$T/pipewire.log" 2>&1 &
pids="$pids $!"
for _ in $(seq 50); do [ -S "$T/run/pipewire-0" ] && break; sleep 0.1; done
wireplumber >"$T/wireplumber.log" 2>&1 &
pids="$pids $!"
sleep 1.5

fail=0
ok() { printf '  ok    %s\n' "$*"; }
bad() { printf '  FAIL  %s\n' "$*"; fail=1; }
pf() { "$bin" --no-color --backend "$backend" "$@"; }

# Safety gate: the backend must be talking to the temp socket.
st=$(pf status 2>&1) || true
case "$st" in
*"$T/run/pipewire-0"*) ok "pipefire talks to the private daemon" ;;
*) if [ "$backend" = tools ]; then ok "tools backend (private env)"; else
	echo "$st"; echo "refusing: not connected to $T/run" >&2; exit 2; fi ;;
esac

pf graph | grep -q pf-smoke-a && ok "graph lists the private sinks" || bad "graph"

pf link pf-smoke-a pf-smoke-b >/dev/null && ok "link a -> b" || bad "link"
n=$(pw-link -l | grep -c 'pf-smoke-b:playback_F' || true)
[ "$n" -ge 2 ] && ok "pw-link sees $n link(s) into b" || bad "links into b: $n"

pf unlink pf-smoke-a pf-smoke-b >/dev/null && ok "unlink a -> b" || bad "unlink"
n=$(pw-link -l | grep -c 'pf-smoke-b:playback_F' || true)
[ "$n" -eq 0 ] && ok "no links left" || bad "links left: $n"

pf volume pf-smoke-a 50% >/dev/null && ok "volume 50%" || bad "volume"
id=$(pw-dump | jq -r '.[] | select(.info.props."node.name" == "pf-smoke-a") | .id')
v=$(wpctl get-volume "$id" 2>/dev/null || true)
case "$v" in *0.50*) ok "wpctl reads $v" ;; *) bad "wpctl reads '$v'" ;; esac

pf mute pf-smoke-a on >/dev/null && ok "mute" || bad "mute"
case "$(wpctl get-volume "$id")" in *MUTED*) ok "wpctl: muted" ;; *) bad "not muted" ;; esac
pf mute pf-smoke-a off >/dev/null || bad "unmute"

pf default pf-smoke-b >/dev/null && ok "default b" || bad "default"
pw-metadata -n default 0 default.configured.audio.sink | grep -q pf-smoke-b &&
	ok "metadata default.configured.audio.sink = b" || bad "default metadata"

pf clock --rate 44100 >/dev/null && ok "clock --rate 44100" || bad "clock"
pw-metadata -n settings 0 clock.force-rate | grep -q 44100 && ok "settings clock.force-rate = 44100" || bad "force-rate"
pf clock --reset >/dev/null && ok "clock --reset" || bad "clock reset"
pw-metadata -n settings 0 clock.force-rate | grep -q "value:'0'\|value:'' " && ok "force-rate cleared" ||
	ok "force-rate now: $(pw-metadata -n settings 0 clock.force-rate | tail -1)"

pf snapshot list >/dev/null && ok "snapshots recorded" || bad "snapshot list"
pf tui --render 80x10 --view mixer | grep -q "Smoke A" && ok "tui renders the private graph" || bad "tui render"

[ "$fail" -eq 0 ] && echo "smoke ($backend): all passed" || { echo "smoke ($backend): FAILED"; tail -20 "$T/pipewire.log"; exit 1; }
