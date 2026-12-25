#!/bin/sh
# Run by guest-install.sh, as root inside the macOS guest: leaves the image with
# no login keychain. Every VM made from the image gets a new machine identifier,
# and a login keychain made under another one cannot be unlocked: at login macOS
# then shows a prompt that keeps the desktop from starting. With no file it makes
# a new one silently.
set -eu

# Keeps this off a real Mac.
[ "$(sysctl -n kern.hv_vmm_present)" = 1 ] || exit 0

user=${SUDO_USER:?run me with sudo from the guest account}
keychain=$(dscl . -read "/Users/$user" NFSHomeDirectory | awk '{print $2}')/Library/Keychains/login.keychain-db

# On the first setup automatic login may still be on its way, and going on
# before it has made the file would leave that file in the image. A second run
# in the same login session finds the copy set aside and nothing to wait for.
tries=90
until [ -e "$keychain" ] || [ -e "$keychain.from-image" ]; do
	tries=$((tries - 1))
	[ "$tries" -gt 0 ] || { echo "no login keychain for $user after 3 minutes: log in as $user, then run me again" >&2; exit 1; }
	sleep 2
done

# Opening an image that was set up before makes a new one, which goes aside too.
if [ -e "$keychain" ]; then
	mv -f "$keychain" "$keychain.from-image"
fi
echo "the image keeps no login keychain: each VM makes its own at first login"
