#!/bin/sh
# Run as root inside the macOS guest, from the shared folder:
#   sudo "/Volumes/My Shared Files/agent/guest-install.sh"
# Installs backroom-agent as a LaunchDaemon so it starts at every boot, before
# anyone logs in, and keeps the guest awake and logged in for screenshots.
set -eu

if [ "$(id -u)" -ne 0 ]; then
	echo "run me with sudo" >&2
	exit 1
fi
src=$(cd "$(dirname "$0")" && pwd)
label=dev.backroom.agent

mkdir -p /usr/local/libexec
install -m 755 -o root -g wheel "$src/backroom-agent" /usr/local/libexec/backroom-agent

cat > "/Library/LaunchDaemons/$label.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>$label</string>
	<key>ProgramArguments</key><array><string>/usr/local/libexec/backroom-agent</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>StandardErrorPath</key><string>/var/log/backroom-agent.log</string>
	<key>StandardOutPath</key><string>/var/log/backroom-agent.log</string>
</dict>
</plist>
PLIST
chown root:wheel "/Library/LaunchDaemons/$label.plist"
chmod 644 "/Library/LaunchDaemons/$label.plist"

launchctl bootout "system/$label" 2>/dev/null || true
launchctl bootstrap system "/Library/LaunchDaemons/$label.plist"

# A CI guest should never sleep or lock.
pmset -a sleep 0 displaysleep 0 disksleep 0 >/dev/null
defaults write /Library/Preferences/com.apple.screensaver loginWindowIdleTime 0 2>/dev/null || true

echo "backroom-agent installed and running"

# Every VM made from this image gets a new machine identifier, and a login
# keychain made under another one cannot be unlocked: at login macOS then shows
# a prompt that keeps the desktop from starting. With no file it makes a new one
# silently. The check for a virtual machine keeps this off a real Mac.
if [ "$(sysctl -n kern.hv_vmm_present)" = 1 ]; then
	user=${SUDO_USER:?run me with sudo from the guest account}
	keychain=$(dscl . -read "/Users/$user" NFSHomeDirectory | awk '{print $2}')/Library/Keychains/login.keychain-db
	if [ ! -e "$keychain.from-image" ]; then
		# Automatic login may still be on its way. Going on before it has made
		# the file would leave that file in the image.
		tries=90
		until [ -e "$keychain" ]; do
			tries=$((tries - 1))
			[ "$tries" -gt 0 ] || { echo "no login keychain for $user after 3 minutes: log in as $user, then run me again" >&2; exit 1; }
			sleep 2
		done
		mv "$keychain" "$keychain.from-image"
	fi
	echo "the image keeps no login keychain: each VM makes its own at first login"
fi
