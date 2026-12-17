package wsl

import "golang.org/x/sys/windows/registry"

const (
	// userKey is WSL's per-user settings key under HKEY_CURRENT_USER.
	userKey = `Software\Microsoft\Windows\CurrentVersion\Lxss`
	// welcomeValue is the DWORD WSL reads each time it registers a distro
	// (_LaunchOOBEIfNeeded in WSL's src/windows/service/exe/LxssUserSession.cpp).
	// While it is absent or 0 and the new distro is the user's only one, WSL
	// opens its welcome window (wslsettings) on the desktop and sets it to 1. With
	// another distro registered it sets it to 1 and opens nothing.
	welcomeValue = "OOBEComplete"
)

// MarkWelcomeSeen sets WSL's first-use flag for the current user, so the next
// import does not open WSL's welcome window on the host desktop. A successful
// import leaves the flag at 1 either way, so the only difference it makes is
// the window. A flag that is already set is left alone. It is nil off Windows.
var MarkWelcomeSeen = func() error { return markWelcomeSeen(registry.CURRENT_USER, userKey) }

func markWelcomeSeen(root registry.Key, path string) error {
	k, _, err := registry.CreateKey(root, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { _ = k.Close() }()
	if v, _, err := k.GetIntegerValue(welcomeValue); err == nil && v != 0 {
		return nil
	}
	return k.SetDWordValue(welcomeValue, 1)
}
