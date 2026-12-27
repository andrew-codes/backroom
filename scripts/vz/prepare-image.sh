#!/bin/sh
# One-time setup of a macOS base image: create the guest's account and install
# the guest agent. See docs/backends/macos.md.
# Run `bin/backroom image pull <name:tag>` first.
#
# With macOS 27 on the Mac and in the image this needs no window and no click,
# and needs --accept-macos-license. Otherwise a window opens for Setup Assistant.
set -eu

usage() {
	cat <<MSG
usage: scripts/vz/prepare-image.sh [options] [name[:tag]]   (default macos:latest)
  --accept-macos-license  you accept Apple's macOS license for this guest (setup without clicks)
  --by-hand               open a window and set the guest up yourself
  --user NAME             guest account's user name (default backroom)
  --full-name NAME        guest account's full name (default Backroom Guest)
BACKROOM_GUEST_PASSWORD sets the guest password; without it one is generated.
MSG
}

ref=
accept=
byhand=
user=backroom
full_name="Backroom Guest"
while [ $# -gt 0 ]; do
	case "$1" in
	--accept-macos-license) accept=--accept-macos-license ;;
	--by-hand) byhand=1 ;;
	--user) user=${2:?--user needs a name}; shift ;;
	--full-name) full_name=${2:?--full-name needs a name}; shift ;;
	-h | --help) usage; exit 0 ;;
	-*) echo "unknown option $1" >&2; usage >&2; exit 2 ;;
	*) ref=$1 ;;
	esac
	shift
done
ref=${ref:-macos:latest}
name=${ref%%:*}
tag=latest
case "$ref" in *:*) tag=${ref#*:} ;; esac

root=$(cd "$(dirname "$0")/../.." && pwd)
bin=${BACKROOM_BIN_DIR:-$root/bin}
home=${BACKROOM_HOME:-$HOME/Library/Application Support/backroom}
image="$home/vz/images/$name/$tag"

for f in "$bin/backroom" "$bin/backroom-vzhost" "$bin/backroom-agent"; do
	[ -x "$f" ] || { echo "missing $f: run 'make build' first" >&2; exit 1; }
done
[ -f "$image/disk.img" ] || { echo "image $name:$tag not found at $image: run 'bin/backroom image pull $ref' first" >&2; exit 1; }

if [ -n "$byhand" ]; then
	way="by-hand: you asked for --by-hand"
else
	# Fails, saying why, when setup without clicks applies and must not go ahead.
	way=$("$bin/backroom-vzhost" setup-way --image "$image" $accept) || exit 2
fi

stage=$(mktemp -d)
host_pid=
cleanup() {
	if [ -n "$host_pid" ]; then
		kill "$host_pid" 2>/dev/null || true
		wait "$host_pid" 2>/dev/null || true
	fi
	BACKROOM_HOME="$home" "$bin/backroom" down prepare-check >/dev/null 2>&1 || true
	rm -rf "$stage"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
mkdir "$stage/agent"
cp "$bin/backroom-agent" "$root/scripts/vz/guest-install.sh" "$root/scripts/vz/guest-keychain.sh" "$stage/agent/"
attempt=$(uuidgen)
echo "$attempt" >"$stage/agent/setup-attempt"

fail() {
	echo "$1" >&2
	[ -s "$stage/host.log" ] && tail -5 "$stage/host.log" >&2
	if [ -s "$stage/ssh.log" ]; then
		tail -1 "$stage/ssh.log" >&2
		if grep -q 'No route to host' "$stage/ssh.log"; then
			echo "macOS may be keeping this program off the local network: run from Terminal or over SSH, or allow the app that runs it in System Settings > Privacy & Security > Local Network" >&2
		fi
	fi
	exit 1
}

# wait_for <seconds> <what> <command...> retries until the command succeeds,
# giving up early when the guest's host process is gone.
wait_for() {
	deadline=$(($(date +%s) + $1))
	what=$2
	shift 2
	until "$@"; do
		kill -0 "$host_pid" 2>/dev/null || fail "the guest stopped while waiting for $what"
		[ "$(date +%s)" -lt "$deadline" ] || fail "gave up waiting for $what; remove the image and pull it again before retrying"
		sleep 2
	done
}

guest_ssh() {
	# Only the password authenticates: no key or agent of yours is offered to the guest.
	SSH_ASKPASS="$stage/askpass" SSH_ASKPASS_REQUIRE=force ssh -F /dev/null \
		-o "UserKnownHostsFile=\"$stage/known_hosts\"" -o StrictHostKeyChecking=accept-new \
		-o PubkeyAuthentication=no -o IdentityAgent=none -o NumberOfPasswordPrompts=1 \
		-o PreferredAuthentications=password,keyboard-interactive \
		-o ConnectTimeout=5 -o ServerAliveInterval=15 -o LogLevel=ERROR \
		"$user@$address" "$@"
}

guest_sudo() {
	printf '%s\n' "$BACKROOM_GUEST_PASSWORD" | guest_ssh "sudo -S -p '' $1"
}

stopped() { ! kill -0 "$host_pid" 2>/dev/null; }

remote_login() { guest_ssh true 2>"$stage/ssh.log"; }

set_up_without_clicks() {
	echo "setup: no clicks (macOS guest provisioning); this takes a few minutes"
	BACKROOM_GUEST_PASSWORD=${BACKROOM_GUEST_PASSWORD:-$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 20)}
	export BACKROOM_GUEST_PASSWORD
	printf '#!/bin/sh\nprintf "%%s\\n" "$BACKROOM_GUEST_PASSWORD"\n' >"$stage/askpass"
	chmod 700 "$stage/askpass"
	# Kept with the image: the account exists once the guest has started.
	(umask 077 && printf 'user=%s\npassword=%s\n' "$user" "$BACKROOM_GUEST_PASSWORD" >"$image/guest-account")

	"$bin/backroom-vzhost" provision --image "$image" --user "$user" --full-name "$full_name" $accept \
		>"$stage/host.out" 2>"$stage/host.log" &
	host_pid=$!

	wait_for 600 "the guest's network address" grep -q '^address: ' "$stage/host.out"
	address=$(sed -n 's/^address: //p' "$stage/host.out")
	echo "guest has address $address; waiting for Remote Login"
	wait_for 900 "Remote Login" remote_login

	echo "installing backroom-agent"
	COPYFILE_DISABLE=1 tar -C "$stage" -cf - agent | guest_ssh 'rm -rf /tmp/agent && tar -C /tmp -xf -' ||
		fail "could not copy the agent into the guest"
	guest_sudo 'sh /tmp/agent/guest-install.sh' || fail "could not install the agent in the guest"
	guest_ssh 'rm -rf /tmp/agent' || true

	echo "shutting the guest down"
	# The connection may drop before ssh reports success.
	guest_sudo 'shutdown -h now' >/dev/null 2>&1 || true
	wait_for_stop=$(($(date +%s) + 180))
	until stopped; do
		[ "$(date +%s)" -lt "$wait_for_stop" ] || fail "the guest did not shut down"
		sleep 2
	done
	wait "$host_pid" || fail "the guest's host process failed"
	host_pid=
	unset BACKROOM_GUEST_PASSWORD
	echo "the guest account's name and password are in $image/guest-account"
}

set_up_by_hand() {
	echo "setup: by hand (${way#by-hand: })"
	cat <<MSG
A window with the guest will open. In it:
  1. Click through Setup Assistant and create a user.
  2. Open Terminal and run:  sudo "/Volumes/My Shared Files/agent/guest-install.sh"
  3. Shut the guest down from the Apple menu, then come back here.
MSG
	"$bin/backroom-vzhost" prepare --image "$image" --share "$stage/agent" || true

	printf 'Press Return once the guest has shut down: '
	read -r _
}

# Not ready until this setup is proved below: a run that fails or is interrupted
# must not leave an image that VMs are told carries a finished setup.
sed -i '' 's/"agent_ready": true/"agent_ready": false/' "$image/image.json"

case "$way" in
no-clicks) set_up_without_clicks ;;
*) set_up_by_hand ;;
esac

# within <seconds> <command...> kills a command that is still running then. An
# agent that took a command may never return it. Not `alarm` then `exec`: a Go
# program such as backroom ignores SIGALRM.
within() {
	perl -e '$left = shift; defined($pid = fork) or exit 1; $pid or exec @ARGV or exit 127;
		$SIG{ALRM} = sub { kill "KILL", $pid }; alarm $left; waitpid $pid, 0; exit($? ? 1 : 0)' "$@"
}

# guest_runs <seconds> <command...> retries the command in the check VM until it
# succeeds. The limit is wall-clock and covers the try in flight.
guest_runs() {
	deadline=$(($(date +%s) + $1))
	shift
	while left=$((deadline - $(date +%s))) && [ "$left" -gt 0 ]; do
		within "$left" "$bin/backroom" exec prepare-check -- "$@" >/dev/null 2>&1 && return 0
		sleep 2
	done
	return 1
}

# `up` does not wait for the agent of an image that is not ready.
agent_answers() {
	guest_runs 300 true ||
		{ echo "the guest agent did not answer in time: run guest-install.sh in the guest until it says the agent is installed" >&2; return 1; }
}

# The account made without clicks logs in by itself, so a VM where Finder never
# starts is stuck at login. By hand, automatic login is the person's choice.
desktop_started() {
	[ "$way" = no-clicks ] || return 0
	guest_runs 180 pgrep -x Finder || { echo "the guest's desktop did not start" >&2; return 1; }
}

# guest-install.sh leaves this run's number only when it got to its end.
setup_passed() {
	got=$(within 60 "$bin/backroom" exec prepare-check -- cat /usr/local/libexec/backroom-setup-attempt 2>/dev/null) && [ "$got" = "$attempt" ] ||
		{ echo "guest-install.sh did not finish in this setup: run it in the guest until it says the agent is installed" >&2; return 1; }
}

# Prove the image by booting a throwaway VM, then mark it ready.
cfg="$stage/verify.yaml"
cat > "$cfg" <<YAML
version: 1
name: prepare-check
image: {name: $name, tag: $tag}
resources: {cpus: 2, memory: 4GiB, disk: 64GiB}
YAML
export BACKROOM_HOME="$home"
if "$bin/backroom" -c "$cfg" up && agent_answers && within 60 "$bin/backroom" exec prepare-check -- sw_vers && setup_passed && desktop_started; then
	sed -i '' 's/"agent_ready": false/"agent_ready": true/' "$image/image.json"
	echo "image $name:$tag is ready"
else
	echo "the check VM failed; image left not-ready. See docs/backends/macos.md" >&2
	exit 1
fi
