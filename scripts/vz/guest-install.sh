#!/bin/sh
# Run as root inside the macOS guest, from the shared folder:
#   sudo "/Volumes/My Shared Files/agent/guest-install.sh"
# Installs backroom-agent as a LaunchDaemon so it starts at every boot, before
# anyone logs in, and keeps the guest awake and logged in for screenshots.
# The daemon is installed only once guest-keychain.sh passes: the host marks an
# image ready when its agent answers, so a failed check must leave no agent.
set -eu

if [ "$(id -u)" -ne 0 ]; then
	echo "run me with sudo" >&2
	exit 1
fi
src=$(cd "$(dirname "$0")" && pwd)
label=dev.backroom.agent

# An earlier setup of this image left a daemon that would answer for this one.
launchctl bootout "system/$label" 2>/dev/null || true
rm -f "/Library/LaunchDaemons/$label.plist"

sh "$src/guest-keychain.sh"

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

launchctl bootstrap system "/Library/LaunchDaemons/$label.plist"

# A CI guest should never sleep or lock.
pmset -a sleep 0 displaysleep 0 disksleep 0 >/dev/null
defaults write /Library/Preferences/com.apple.screensaver loginWindowIdleTime 0 2>/dev/null || true

echo "backroom-agent installed and running"
