#!/bin/sh
# Run by guest-install.sh, as root inside the macOS guest: returns once the
# account's first login has finished and its login keychain is written, and
# leaves the keychain in the image. At a first login macOS creates the file and
# leaves it empty for a moment; a VM shut down then keeps the empty file, and at
# its next login a prompt keeps the desktop from starting. A VM made from an
# image with a written keychain does not go through that moment.
set -eu

# Keeps this off a real Mac.
[ "$(sysctl -n kern.hv_vmm_present)" = 1 ] || exit 0

user=${SUDO_USER:?run me with sudo from the guest account}
keychain=$(dscl . -read "/Users/$user" NFSHomeDirectory | awk '{print $2}')/Library/Keychains/login.keychain-db

# On the first setup automatic login may still be on its way. Finder starts after
# loginwindow has opened the keychain, so it marks the login as finished; the
# file alone does not, because it exists before it has anything in it.
tries=90
until pgrep -x -u "$user" Finder >/dev/null && [ -s "$keychain" ]; do
	tries=$((tries - 1))
	[ "$tries" -gt 0 ] || { echo "no finished login with a login keychain for $user after 3 minutes: log in as $user, restart if no desktop appears, then run me again" >&2; exit 1; }
	sleep 2
done
echo "the image keeps $user's login keychain: every VM made from it gets what is saved there"
