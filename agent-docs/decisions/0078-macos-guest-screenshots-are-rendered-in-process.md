# 0078 - Screenshots of macOS guests are rendered inside the host process

Status: accepted. Supersedes the screenshot part of the "Headless" line of 0009, which captured the offscreen view.

- Ask: a screenshot of a macOS guest at its desktop shows the desktop, with the Mac's screen locked or not, and with the VM started from the desktop session or over SSH. Without a picture, the command says so and writes no black file.
- Cause: a macOS guest is drawn through a `CAMetalLayer`. `cacheDisplayInRect:` leaves that layer black. Seen on macOS 27.3.1 with a macOS 27.3.1 guest.
- Fix: `shootLayer` in `cmd/backroom-vzhost/screen_darwin.m` renders the display with `CARenderer` into a Metal texture and encodes that. `CARenderer` is public API since macOS 10.13. It reads the frames in our own process, so it needs no Screen Recording permission and no picture from the window server.
- The view's layer stays in its window. `CARenderer` takes the layer it draws away from the window, and from then on that layer keeps the frame it has: every later screenshot showed the first one. The renderer gets a layer of its own that shares the `contents` of the guest's layer.
- Attach at boot: every headless guest gets its offscreen view when its event loop starts, not only a Linux guest. A view attached later gets no frame until the guest next draws, and an idle desktop stayed empty for as long as it was watched (3 s).
- No frame: a layer with no frame still reports contents and renders black. `shootLayer` renders once over magenta. If only magenta shows, there is no frame, `Machine.Screenshot` returns `vzhost.ErrNoFrame`, and `Host.screenshot` retries for `frameWait` before it reports the error. The picture itself is rendered over black, so magenta never reaches a file.
- Frames arrive on the main thread, so the wait is in Go, between two calls. A wait inside one call blocks the frames it waits for.
- A black PNG now means that the guest's screen is black.
- Tried on macOS 27.3.1, with the VM started from the desktop session and over SSH: screen unlocked, screen saver on, display asleep, and locked with Lock Screen. Under Lock Screen, a guest that already ran and a guest started after the lock both showed their desktop. `CGSSessionScreenIsLocked` is set in the last three states. On a Mac that asks for no password after the screen saver, waking the display clears it, except under Lock Screen. Not tried: a Mac with nobody logged in at the console, and macOS older than 27.
- Linux guests keep `shootSurface`, because their pixels carry alpha 0. They share the wait for the first frame.

## Not chosen

- `CGWindowListCreateImage`: removed from the SDK in macOS 15, and black for a VM started over SSH.
- ScreenCaptureKit: failed with error -3811 on a locked Mac, and it needs the Screen Recording permission.
- `-[VZGraphicsDisplay _takeScreenshotWithCompletionHandler:]`: private, and it crashed the virtual machine service, which ends the guest.
- `_VZVNCServer`: private, and it opens a network port to the guest's screen.
