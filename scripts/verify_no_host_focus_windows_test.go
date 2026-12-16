package scripts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestVerifyNoHostFocusOffInputDesktop runs scripts/verify-no-host-focus.sh on
// a desktop that is never the input desktop. That is how the user's own
// desktop stands while Windows is locked, the session is disconnected or a UAC
// prompt holds the secure desktop: user32 then has no foreground window and no
// pointer position to give. The script once read "0|0,0" there both before and
// after driving the guest, found the two equal and printed PASS. A reading that
// cannot be taken is no verdict, so the script must exit 2 before it drives the
// guest. The fake backroom accepts every command, so only the host probe
// decides the outcome.
func TestVerifyNoHostFocusOffInputDesktop(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "backroom")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.txt")
	run := filepath.Join(dir, "run.sh")
	script := fmt.Sprintf("cd '%s' && exec bash verify-no-host-focus.sh -b '%s' demo > '%s' 2>&1\n",
		filepath.ToSlash(here), filepath.ToSlash(fake), filepath.ToSlash(out))
	if err := os.WriteFile(run, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}

	code := runOnHiddenDesktop(t, windows.EscapeArg(sh)+" "+windows.EscapeArg(run))
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if code != 2 || !strings.Contains(string(got), "INCONCLUSIVE: host probe failed") {
		t.Fatalf("want exit 2 with INCONCLUSIVE: host probe failed, got exit %d:\n%s", code, got)
	}
	for _, never := range []string{"PASS", "ok: backroom"} {
		if strings.Contains(string(got), never) {
			t.Errorf("output has %q, but an unreadable desktop must stop the script before it drives the guest:\n%s", never, got)
		}
	}
}

// runOnHiddenDesktop starts cmdline on a new desktop of this process's window
// station and returns its exit code. Nothing ever switches to that desktop, so
// it is never the input desktop and no window opened there reaches the screen.
func runOnHiddenDesktop(t *testing.T, cmdline string) uint32 {
	t.Helper()
	user32 := windows.NewLazySystemDLL("user32.dll")
	createDesktop := user32.NewProc("CreateDesktopW")
	closeDesktop := user32.NewProc("CloseDesktop")

	name, err := windows.UTF16PtrFromString(fmt.Sprintf("backroom-focus-test-%d", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	const genericAll = 0x10000000
	desk, _, err := createDesktop.Call(uintptr(unsafe.Pointer(name)), 0, 0, 0, genericAll, 0)
	if desk == 0 {
		t.Fatalf("CreateDesktopW: %v", err)
	}
	t.Cleanup(func() {
		if ok, _, err := closeDesktop.Call(desk); ok == 0 {
			t.Errorf("CloseDesktop: %v", err)
		}
	})

	cmd, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		t.Fatal(err)
	}
	si := windows.StartupInfo{Desktop: name}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(nil, cmd, nil, nil, false, windows.CREATE_NO_WINDOW, nil, nil, &si, &pi); err != nil {
		t.Fatalf("CreateProcess %s: %v", cmdline, err)
	}
	for _, h := range []windows.Handle{pi.Thread, pi.Process} {
		t.Cleanup(func() {
			if err := windows.CloseHandle(h); err != nil {
				t.Errorf("CloseHandle: %v", err)
			}
		})
	}

	const timeoutMs = 120_000
	if ev, err := windows.WaitForSingleObject(pi.Process, timeoutMs); ev != windows.WAIT_OBJECT_0 {
		t.Fatalf("%s did not end within %d ms (wait %#x, %v; terminate: %v)",
			cmdline, timeoutMs, ev, err, windows.TerminateProcess(pi.Process, 1))
	}
	var code uint32
	if err := windows.GetExitCodeProcess(pi.Process, &code); err != nil {
		t.Fatal(err)
	}
	return code
}
