# 0079 - macOS images keep a finished login keychain

Status: accepted. Supersedes the point of 0009 that the image keeps no login keychain.

- A VM unlocks the image's login keychain with the account's password, under its new machine identifier. 0009 said it could not. The prompt it saw comes from a damaged keychain file.
- At a first login macOS creates `login.keychain-db` and leaves it empty for about 0.4 seconds. A VM shut down then keeps the empty file, and at its next login `loginwindow` shows a prompt before Finder starts. One restart clears it: macOS renames the file to `login_renamed_N.keychain-db` and makes a new one.
- `guest-keychain.sh` waits until the account's Finder runs and the file is not empty, then leaves it. The file's existence alone is not enough. A VM made from such an image never has the empty moment.
- `guest-install.sh` changes nothing until that check passes, and last writes the number `prepare-image.sh` gave this setup. The host marks an image ready only when it reads that number back: an earlier setup's agent answers even when this one failed or never ran.
- Anything saved in the image's keychain reaches every VM made from it. The docs say so.
- Images set up under 0009 have no keychain and keep working; each of their VMs makes its own at first login until the image is set up again.
