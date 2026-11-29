package hyperv

import (
	"context"
	"fmt"
	"strings"

	"github.com/andrew-codes/backroom/internal/input"
)

// KeyAction is one virtual-key transition sent to the guest keyboard.
type KeyAction struct {
	VK   int // Windows virtual-key code
	Down bool
}

var namedVK = map[string]int{
	"enter": 0x0D, "tab": 0x09, "space": 0x20, "backspace": 0x08, "delete": 0x2E,
	"escape": 0x1B, "insert": 0x2D, "home": 0x24, "end": 0x23, "pageup": 0x21,
	"pagedown": 0x22, "left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28,
	"-": 0xBD, "=": 0xBB, "[": 0xDB, "]": 0xDD, "\\": 0xDC, ";": 0xBA, "'": 0xDE,
	",": 0xBC, ".": 0xBE, "/": 0xBF, "`": 0xC0,
}

var modVK = map[string]int{"shift": 0xA0, "ctrl": 0xA2, "alt": 0xA4, "super": 0x5B}

// VirtualKey maps an input key name to its Windows virtual-key code.
func VirtualKey(key string) (int, error) {
	if vk, ok := namedVK[key]; ok {
		return vk, nil
	}
	if len(key) == 1 {
		switch c := key[0]; {
		case c >= 'a' && c <= 'z':
			return int(c - 'a' + 'A'), nil
		case c >= '0' && c <= '9':
			return int(c), nil
		}
	}
	var n int
	if _, err := fmt.Sscanf(key, "f%d", &n); err == nil && n >= 1 && n <= 12 {
		return 0x70 + n - 1, nil
	}
	return 0, fmt.Errorf("no virtual key for %q", key)
}

// KeyActions turns a key press into modifier-down, key down, key up and
// modifier-up transitions.
func KeyActions(p input.Press) ([]KeyAction, error) {
	vk, err := VirtualKey(p.Key)
	if err != nil {
		return nil, err
	}
	var acts []KeyAction
	for _, m := range p.Mods {
		acts = append(acts, KeyAction{VK: modVK[m], Down: true})
	}
	acts = append(acts, KeyAction{VK: vk, Down: true}, KeyAction{VK: vk})
	for i := len(p.Mods) - 1; i >= 0; i-- {
		acts = append(acts, KeyAction{VK: modVK[p.Mods[i]]})
	}
	return acts, nil
}

// Mouse buttons are 1-based indexes in Msvm_SyntheticMouse.
var mouseButton = map[string]int{input.ButtonLeft: 1, input.ButtonRight: 2, input.ButtonMiddle: 3}

// MouseButton returns the Msvm_SyntheticMouse index of a button name; empty is left.
func MouseButton(name string) (int, error) {
	if name == "" {
		name = input.ButtonLeft
	}
	b, ok := mouseButton[name]
	if !ok {
		return 0, fmt.Errorf("unknown pointer button %q", name)
	}
	return b, nil
}

// SendKeys sends key transitions to the guest through Msvm_Keyboard, which the
// hypervisor feeds to the VM's synthetic keyboard. Nothing goes through the
// host's input stack or a console window.
func (p PowerShell) SendKeys(ctx context.Context, name string, acts []KeyAction) error {
	var b strings.Builder
	for _, a := range acts {
		method := "ReleaseKey"
		if a.Down {
			method = "PressKey"
		}
		fmt.Fprintf(&b, "$r = Invoke-CimMethod -InputObject $kb -MethodName %s -Arguments @{ keyCode = [uint32]%d }\nif ($r.ReturnValue -ne 0) { throw ('%s failed: ' + $r.ReturnValue) }\nStart-Sleep -Milliseconds 20\n", method, a.VK, method)
	}
	_, err := p.Runner.Run(ctx, fmt.Sprintf(inputPrelude, quote(HostName(name)), "Msvm_Keyboard", "$kb")+b.String())
	return err
}

// SendPointer moves the guest pointer to pixel (x, y) through Msvm_SyntheticMouse
// and, when button is not 0, clicks it (press, then release).
func (p PowerShell) SendPointer(ctx context.Context, name string, x, y, button int) error {
	script := fmt.Sprintf(inputPrelude, quote(HostName(name)), "Msvm_SyntheticMouse", "$mouse") + displaySizeScript +
		fmt.Sprintf("if (%d -lt 0 -or %d -lt 0 -or %d -ge $w -or %d -ge $h) { throw ('point %d,%d is outside the ' + $w + 'x' + $h + ' guest display') }\n", x, y, x, y, x, y) +
		fmt.Sprintf("$r = Invoke-CimMethod -InputObject $mouse -MethodName SetAbsolutePosition -Arguments @{ HorizontalPosition = [int32]%d; VerticalPosition = [int32]%d }\n"+
			"if ($r.ReturnValue -ne 0) { throw ('SetAbsolutePosition failed: ' + $r.ReturnValue) }\n", x, y)
	if button != 0 {
		for _, down := range []string{"$true", "$false"} {
			script += fmt.Sprintf("$r = Invoke-CimMethod -InputObject $mouse -MethodName SetButtonState -Arguments @{ buttonIndex = [uint32]%d; isDown = %s }\n"+
				"if ($r.ReturnValue -ne 0) { throw ('SetButtonState failed: ' + $r.ReturnValue) }\nStart-Sleep -Milliseconds 40\n", button, down)
		}
	}
	_, err := p.Runner.Run(ctx, script)
	return err
}

// displaySizeScript sets $w and $h to the current guest display resolution, the
// same way screenshotScript reads it, with a 1024x768 fallback.
const displaySizeScript = `$w = 1024; $h = 768
$ctrl = Get-CimAssociatedInstance -InputObject $vm -ResultClassName Msvm_SyntheticDisplayController | Select-Object -First 1
if ($ctrl) {
  $head = Get-CimAssociatedInstance -InputObject $ctrl -ResultClassName Msvm_VideoHead | Select-Object -First 1
  if ($head -and $head.CurrentHorizontalResolution -gt 0 -and $head.CurrentVerticalResolution -gt 0) {
    $w = [int]$head.CurrentHorizontalResolution; $h = [int]$head.CurrentVerticalResolution
  }
}
`

// inputPrelude finds the VM and one of its input devices: %s are the quoted VM
// host name, the CIM class and the variable that receives the device.
const inputPrelude = `$ns = 'root\virtualization\v2'
$vm = Get-CimInstance -Namespace $ns -ClassName Msvm_ComputerSystem -Filter ("ElementName='" + (%s) + "'")
if (-not $vm) { throw 'vm not found' }
%[3]s = Get-CimAssociatedInstance -InputObject $vm -ResultClassName %[2]s | Select-Object -First 1
if (-not %[3]s) { throw 'the vm has no %[2]s; is it running?' }
`
