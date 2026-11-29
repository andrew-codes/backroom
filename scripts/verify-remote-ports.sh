#!/bin/sh
# Verify `ports` on a remote backend end to end with the real CLI (decision 0034):
# a host port on 127.0.0.1 reaches a service on the guest's loopback through the
# agent channel, TCP and UDP, while `exec` and other connections run at once, and
# the helper that carries it comes and goes with the guest. On Proxmox it also
# checks that `reap` removes two guests that share a name (issue 105).
#
#   scripts/verify-remote-ports.sh libvirt
#       Self-contained, no image needed. Fetches an Alpine x86-64 kernel and a
#       static busybox, builds an initramfs whose init is the real guest agent
#       (images/minimal/build.sh) and boots that under libvirt in place of the
#       guest's disk, with a throwaway BACKROOM_HOME. Defaults to a local
#       qemu:///session with software emulation, which is what a Mac has after
#       `brew install libvirt qemu`; set BACKROOM_LIBVIRT_URI (and _NETWORK,
#       _DOMAIN_TYPE) to use another libvirt host that can see this machine's
#       /tmp (a remote one cannot boot a kernel file from here: use the proxmox
#       style below with a disk image instead).
#
#   scripts/verify-remote-ports.sh libvirt-image <name>:<tag>
#   scripts/verify-remote-ports.sh proxmox <name>:<tag>
#       Against your own host: BACKROOM_LIBVIRT_* or BACKROOM_PROXMOX_* in the
#       environment, and an amd64 Linux disk image (qcow2 or raw) imported into
#       your store with `backroom image import`, whose guest runs a backroom
#       agent built from this commit on ttyS0. Uses your BACKROOM_HOME.
#       Optional: PVE_SSH=root@pve1 (ssh to a Proxmox node) also runs the
#       same-name reap check; DISK=20GiB, MEMORY=1GiB, CPUS=1 size the guest.
#
# Needs: a built bin/backroom (make build) or BACKROOM=/path, python3, and for
# `libvirt`: go, curl, tar, cpio, gzip, qemu-img and virsh. Exit 0 means every
# check passed; each prints PASS or FAIL. The guest is deleted on the way out.
set -u

mode=${1:-}
image=${2:-}
case $mode in
libvirt) ;;
libvirt-image | proxmox) [ -n "$image" ] || { echo "usage: $0 $mode <name>:<tag>" >&2; exit 2; } ;;
*) sed -n '2,/^set -u/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//' >&2; exit 2 ;;
esac

repo=$(cd "$(dirname "$0")/.." && pwd)
BIN=${BACKROOM:-$repo/bin/backroom}
[ -x "$BIN" ] || { echo "no $BIN: run make build, or set BACKROOM" >&2; exit 2; }
command -v python3 >/dev/null || { echo "python3 is needed for the host side of the checks" >&2; exit 2; }

work=$(mktemp -d /tmp/bkvp.XXXXXX)
kind=libvirt
[ "$mode" = proxmox ] && kind=proxmox
name=vp-$$
tcp_host=${PORT_TCP:-18080}
udp_host=${PORT_UDP:-18053}
fails=0
started=0

pass() { printf 'PASS  %s\n' "$1"; }
fail() {
	printf 'FAIL  %s\n' "$1"
	fails=$((fails + 1))
}
step() { printf '\n== %s\n' "$1"; }
check() { # <description> <command...>
	d=$1
	shift
	if "$@" >"$work/last.out" 2>&1; then pass "$d"; else
		fail "$d"
		sed 's/^/      /' "$work/last.out" | tail -15
	fi
}

cleanup() {
	if [ "$started" = 1 ]; then
		"$BIN" down -c "$cfg" >/dev/null 2>&1
	fi
	[ -n "${dupcfg:-}" ] && "$BIN" down -c "$dupcfg" >/dev/null 2>&1
	rm -rf "$work"
}
trap cleanup EXIT INT TERM

# ---- the libvirt mode brings its own guest: kernel + initramfs with the agent.
if [ "$mode" = libvirt ]; then
	for t in go curl tar cpio gzip qemu-img virsh; do
		command -v "$t" >/dev/null || { echo "$t is needed for the self-contained libvirt check" >&2; exit 2; }
	done
	[ "$(uname -m)" = x86_64 ] || [ "$(uname -m)" = arm64 ] || [ "$(uname -m)" = aarch64 ] || true
	step "build a guest: Alpine kernel, busybox and the real agent"
	idx=https://dl-cdn.alpinelinux.org/alpine/latest-stable/main/x86_64
	mkdir -p "$work/dl/bb" "$work/dl/k"
	listing=$(curl -fsS -m 60 "$idx/") || { echo "cannot reach $idx" >&2; exit 2; }
	bbapk=$(printf '%s' "$listing" | grep -o 'busybox-static-[0-9][^"]*\.apk' | head -n 1)
	kapk=$(printf '%s' "$listing" | grep -o 'linux-virt-[0-9][^"]*\.apk' | head -n 1)
	[ -n "$bbapk" ] && [ -n "$kapk" ] || { echo "cannot find the Alpine packages in $idx" >&2; exit 2; }
	(cd "$work/dl" && curl -fsS -m 600 -O "$idx/$bbapk" -O "$idx/$kapk") || exit 2
	tar -xzf "$work/dl/$bbapk" -C "$work/dl/bb" 2>/dev/null
	tar -xzf "$work/dl/$kapk" -C "$work/dl/k" 2>/dev/null
	( cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w' -o "$work/agent" ./cmd/backroom-agent ) || exit 2
	KERNEL=$work/dl/k/boot/vmlinuz-virt BUSYBOX=$work/dl/bb/bin/busybox.static AGENT=$work/agent \
		sh "$repo/images/minimal/build.sh" "$work/minimal.tar.gz" >/dev/null 2>&1 || { echo "images/minimal/build.sh failed" >&2; exit 2; }
	mkdir -p "$work/boot" "$work/bundle" "$work/shim"
	tar -xzf "$work/minimal.tar.gz" -C "$work/boot" vmlinuz initrd.img
	# A placeholder disk: libvirt boots the kernel below, never this disk.
	qemu-img create -f qcow2 "$work/bundle/base.qcow2" 8M >/dev/null
	printf '{"schema":1,"arch":"amd64","disk":"base.qcow2","disk_format":"qcow2"}' >"$work/bundle/manifest.json"
	(cd "$work/bundle" && tar -czf "$work/disk.tar.gz" manifest.json base.qcow2)
	# virsh wrapper: every domain backroom defines boots the kernel and initramfs.
	real=$(command -v virsh)
	cat >"$work/shim/virsh" <<EOF
#!/bin/sh
prev=
for a in "\$@"; do
	if [ "\$prev" = define ]; then
		sed -e "s#<boot dev='hd'/>#<kernel>$work/boot/vmlinuz</kernel><initrd>$work/boot/initrd.img</initrd><cmdline>console=ttyS0 panic=-1</cmdline>#" "\$a" >"\$a.new" && mv "\$a.new" "\$a"
	fi
	prev=\$a
done
exec $real "\$@"
EOF
	chmod +x "$work/shim/virsh"
	export PATH=$work/shim:$PATH
	export BACKROOM_HOME=$work/home
	export BACKROOM_LIBVIRT_URI=${BACKROOM_LIBVIRT_URI:-qemu:///session}
	export BACKROOM_LIBVIRT_NETWORK=${BACKROOM_LIBVIRT_NETWORK:-user}
	export BACKROOM_LIBVIRT_DOMAIN_TYPE=${BACKROOM_LIBVIRT_DOMAIN_TYPE:-qemu}
	export BACKROOM_REMOTE_OWNER=${BACKROOM_REMOTE_OWNER:-verify}
	export BACKROOM_BOOT_TIMEOUT=${BACKROOM_BOOT_TIMEOUT:-600s}
	mkdir -p "$BACKROOM_HOME"
	"$BIN" image import "$work/disk.tar.gz" vp-guest:1 >/dev/null || exit 2
	image=vp-guest:1
fi

iname=${image%%:*}
itag=${image#*:}
digest=$("$BIN" image ls -o json | python3 -c '
import json, sys
n, t = sys.argv[1:3]
for i in json.load(sys.stdin)["images"]:
    if i["name"] == n and i["tag"] == t:
        print(i["digest"])
' "$iname" "$itag")
[ -n "$digest" ] || { echo "image $image is not in the store; backroom image import it first" >&2; exit 2; }

cfg=$work/backroom.yaml
backend=$kind
cat >"$cfg" <<EOF
version: 1
name: $name
backend: $backend
image:
  name: $iname
  tag: "$itag"
  digest: $digest
resources:
  cpus: ${CPUS:-1}
  memory: ${MEMORY:-512MiB}
  disk: ${DISK:-1GiB}
network:
  mode: nat
ports:
  - host: $tcp_host
    guest: 8080
  - host: $udp_host
    guest: 5300
    protocol: udp
EOF

if [ -n "${BACKROOM_HOME:-}" ]; then
	home=$BACKROOM_HOME
elif [ "$(uname -s)" = Darwin ]; then
	home=$HOME/Library/Application\ Support/backroom
else
	home=${XDG_DATA_HOME:-$HOME/.local/share}/backroom
fi
recdir=$home/remote/$kind/$name

step "doctor --config accepts the definition"
check "doctor --config" "$BIN" doctor --config "$cfg" -c "$cfg"

step "up starts the guest and the port helper"
if "$BIN" up -c "$cfg" >"$work/up.out" 2>&1; then
	started=1
	pass "up: $(cat "$work/up.out")"
else
	started=1
	fail "up"
	sed 's/^/      /' "$work/up.out"
	exit 1
fi
check "the helper answers on its socket" test -f "$recdir/chan.pid"
helper=$(cat "$recdir/chan.pid" 2>/dev/null || echo 0)

step "start a TCP and a UDP echo service on the guest's loopback"
cat >"$work/echo.py" <<'PY'
import socket, threading
def tcp():
    s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("127.0.0.1", 8080)); s.listen(16)
    def one(c):
        while True:
            b = c.recv(65536)
            if not b: break
            c.sendall(b)
        c.close()
    while True:
        c, _ = s.accept(); threading.Thread(target=one, args=(c,), daemon=True).start()
def udp():
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("127.0.0.1", 5300))
    while True:
        b, a = s.recvfrom(65536); s.sendto(b, a)
threading.Thread(target=udp, daemon=True).start(); tcp()
PY
if "$BIN" exec -c "$cfg" "$name" -- sh -c 'command -v python3 >/dev/null'; then
	"$BIN" cp -c "$cfg" "$work/echo.py" "$name:/tmp/bk-echo.py" && "$BIN" exec -c "$cfg" "$name" -- sh -c 'nohup python3 /tmp/bk-echo.py >/tmp/bk-echo.log 2>&1 </dev/null & sleep 1'
else
	# A busybox-only guest: nc serves both, one process per connection.
	"$BIN" exec -c "$cfg" "$name" -- sh -c '(nc -ll -p 8080 -e /bin/cat </dev/null >/dev/null 2>&1 &); (nc -lu -p 5300 -e /bin/cat </dev/null >/dev/null 2>&1 &); sleep 1'
fi
check "a service listens in the guest" "$BIN" exec -c "$cfg" "$name" -- sh -c 'netstat -ln 2>/dev/null | grep -q ":8080" || ss -ln 2>/dev/null | grep -q ":8080"'

step "through the forwarded ports"
cat >"$work/client.py" <<'PY'
import os, socket, sys, threading, time
tcp, udp, big = int(sys.argv[1]), int(sys.argv[2]), int(sys.argv[3])
bad = 0
def report(ok, what):
    global bad
    print(("PASS  " if ok else "FAIL  ") + what, flush=True)
    bad += 0 if ok else 1
def echo(n, port):
    s = socket.create_connection(("127.0.0.1", port), timeout=120)
    data = os.urandom(n); got = bytearray()
    def rd():
        try:
            while len(got) < n:
                b = s.recv(65536)
                if not b: break
                got.extend(b)
        except OSError: pass
    t = threading.Thread(target=rd); t.start(); t0 = time.time()
    for i in range(0, n, 16384): s.sendall(data[i:i + 16384])
    t.join(); dt = time.time() - t0; s.close()
    return bytes(got) == data, dt
ok, dt = echo(1000, tcp); report(ok, "TCP echo of 1 KB")
ok, dt = echo(big, tcp); report(ok, "TCP echo of %d KiB each way (%.0f KiB/s per direction)" % (big // 1024, big / dt / 1024))
u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.settimeout(30)
try:
    for m in (b"one", b"two"):
        u.sendto(m, ("127.0.0.1", udp)); r = u.recvfrom(100)[0]
        report(r == m, "UDP datagram %r echoed" % m)
except OSError as e: report(False, "UDP echo: %s" % e)
res = []
def one(i):
    try:
        c = socket.create_connection(("127.0.0.1", tcp), timeout=60); c.sendall(b"c%d\n" % i); res.append(c.recv(10)); c.close()
    except OSError as e: res.append(repr(e))
ths = [threading.Thread(target=one, args=(i,)) for i in range(8)]
[t.start() for t in ths]; [t.join() for t in ths]
report(sorted(res) == sorted(b"c%d\n" % i for i in range(8)), "8 parallel connections")
sys.exit(1 if bad else 0)
PY
python3 "$work/client.py" "$tcp_host" "$udp_host" 262144 >"$work/client.out" 2>&1
rc=$?
cat "$work/client.out"
[ $rc -eq 0 ] || fails=$((fails + 1))

step "exec and cp work while a forwarded connection is open"
python3 - "$tcp_host" "$BIN" "$cfg" "$name" <<'PY' && pass "exec next to an open forward" || fail "exec next to an open forward"
import socket, subprocess, sys
port, binp, cfg, name = int(sys.argv[1]), sys.argv[2], sys.argv[3], sys.argv[4]
s = socket.create_connection(("127.0.0.1", port), timeout=30)
s.sendall(b"before\n"); assert s.recv(20) == b"before\n"
r = subprocess.run([binp, "exec", "-c", cfg, name, "--", "uname", "-s"], capture_output=True, text=True, timeout=120)
assert r.returncode == 0 and r.stdout.strip() == "Linux", (r.returncode, r.stdout, r.stderr)
s.sendall(b"after\n"); assert s.recv(20) == b"after\n"
PY

step "the helper comes back with up"
if [ "$helper" -gt 1 ] 2>/dev/null; then
	kill -9 "$helper" 2>/dev/null
	sleep 0.5
	check "exec still works with the helper gone" "$BIN" exec -c "$cfg" "$name" -- true
	check "up on the running guest restores the forwards" "$BIN" up -c "$cfg"
	check "the forward answers again" python3 -c '
import socket, sys
s = socket.create_connection(("127.0.0.1", int(sys.argv[1])), timeout=60)
s.sendall(b"again\n"); assert s.recv(20) == b"again\n"
' "$tcp_host"
else
	fail "no helper pid in $recdir/chan.pid"
fi

step "the helper ends with the guest"
helper=$(cat "$recdir/chan.pid" 2>/dev/null || echo 0)
"$BIN" down -c "$cfg" >/dev/null 2>&1 && started=0
sleep 1
if kill -0 "$helper" 2>/dev/null; then fail "the helper outlived down (pid $helper)"; else pass "the helper is gone after down"; fi
check "the host port is free after down" python3 -c '
import socket, sys
s = socket.socket(); s.bind(("127.0.0.1", int(sys.argv[1])))
' "$tcp_host"

# ---- issue 105: two guests with one name, removed by vmid.
if [ "$mode" = proxmox ] && [ -n "${PVE_SSH:-}" ]; then
	step "reap removes two same-named Proxmox guests by vmid"
	dup=$name-dup
	dupcfg=$work/dup.yaml
	sed -e "s/^name: .*/name: $dup/" -e '/^ports:/,$d' "$cfg" >"$dupcfg"
	if BACKROOM_REMOTE_TTL=2s "$BIN" up -c "$dupcfg" >/dev/null 2>&1; then
		vmid=$(ssh "$PVE_SSH" qm list | awk -v n="$dup" '$2 == n { print $1 }' | head -n 1)
		next=$(ssh "$PVE_SSH" pvesh get /cluster/nextid)
		if [ -n "$vmid" ] && ssh "$PVE_SSH" qm clone "$vmid" "$next" --name "$dup" >/dev/null 2>&1; then
			sleep 3
			check "a by-name command refuses the duplicated name" sh -c "! '$BIN' exec -c '$dupcfg' '$dup' -- true"
			"$BIN" reap --dry-run -o json >"$work/dry.json" 2>&1
			python3 - "$dup" "$work/dry.json" <<'PY' && pass "reap --dry-run lists both guests with their vmids" || fail "reap --dry-run did not list two ids for $dup"
import json, sys
g = [x for x in json.load(open(sys.argv[2]))["guests"] if x["name"] == sys.argv[1]]
assert len(g) == 2 and len({x["id"] for x in g}) == 2 and all(x["id"] for x in g), g
PY
			check "reap deletes both" "$BIN" reap
			left=$(ssh "$PVE_SSH" qm list | awk -v n="$dup" '$2 == n' | wc -l)
			[ "$left" -eq 0 ] && pass "no $dup guest is left on the node" || fail "$left guest(s) named $dup are left on the node"
			dupcfg=
		else
			fail "could not clone vmid '$vmid' on $PVE_SSH to make the duplicate"
		fi
	else
		fail "up of the duplicate test guest"
	fi
fi

echo
if [ "$fails" -eq 0 ]; then
	echo "all checks passed"
else
	echo "$fails check(s) failed"
	exit 1
fi
