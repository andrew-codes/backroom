package hyperv

import (
	"context"
	"encoding/json"
	"fmt"
)

// Preflight is what `backroom doctor` needs to know about Hyper-V on this host.
type Preflight struct {
	// ServiceRunning is true when the Hyper-V Virtual Machine Management
	// service (vmms) exists and runs, which is what the role installs.
	ServiceRunning bool `json:"service_running"`
	// CanManage is true when the current user is an Administrator or a member
	// of the Hyper-V Administrators group.
	CanManage bool `json:"can_manage"`
}

// preflightScript needs no elevation: it reads the service state and the
// caller's own token. S-1-5-32-578 is Hyper-V Administrators.
const preflightScript = `$svc = Get-Service -Name vmms -ErrorAction SilentlyContinue
$p = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
$can = $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator) -or $p.IsInRole([Security.Principal.SecurityIdentifier]'S-1-5-32-578')
@{ service_running = [bool]($svc -and $svc.Status -eq 'Running'); can_manage = [bool]$can } | ConvertTo-Json -Compress`

// RunPreflight runs the preflight script through r.
func RunPreflight(ctx context.Context, r Runner) (Preflight, error) {
	out, err := r.Run(ctx, preflightScript)
	if err != nil {
		return Preflight{}, err
	}
	var p Preflight
	if err := json.Unmarshal(out, &p); err != nil {
		return Preflight{}, fmt.Errorf("hyper-v preflight: unexpected output %q: %w", string(out), err)
	}
	return p, nil
}
