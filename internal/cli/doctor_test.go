package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/doctor"
	"github.com/andrew-codes/backroom/internal/hyperv"
)

// winHost is a Windows host for CLI tests; Hyper-V decides ready or not.
type winHost struct {
	doctor.SystemHost
	pf hyperv.Preflight
}

func (winHost) OS() string                      { return "windows" }
func (winHost) LookPath(string) (string, error) { return "powershell.exe", nil }
func (w winHost) HyperV(_ context.Context) (hyperv.Preflight, error) {
	return w.pf, nil
}

func TestDoctorReady(t *testing.T) {
	d := Deps{Host: winHost{pf: hyperv.Preflight{ServiceRunning: true, CanManage: true}}}
	code, out, _ := execWith(t, d, "doctor")
	if code != ExitOK || !strings.Contains(out, "hyperv (default): ready") || !strings.Contains(out, "at least one backend is ready") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestDoctorNotReadyText(t *testing.T) {
	d := Deps{Host: winHost{}}
	code, out, errOut := execWith(t, d, "doctor")
	if code != ExitError || errOut != "" {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"NOT READY", "FAIL hyper-v", "fix: Enable-WindowsOptionalFeature", "no backend is ready"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestDoctorJSON(t *testing.T) {
	d := Deps{Host: winHost{}}
	code, out, _ := execWith(t, d, "doctor", "-o", "json")
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err, out)
	}
	if code != ExitError || rep.Ready || len(rep.Backends) != 1 || rep.Backends[0].Name != "hyperv" || rep.Backends[0].Reason == "" {
		t.Errorf("code=%d rep=%+v", code, rep)
	}
}

func TestDoctorUnsupportedHostText(t *testing.T) {
	code, out, _ := execWith(t, Deps{Host: otherHost{}}, "doctor")
	if code != ExitError || !strings.Contains(out, "no backend for plan9") {
		t.Errorf("code=%d out=%s", code, out)
	}
}

func TestDoctorRealHost(t *testing.T) {
	code, out, _ := execWith(t, Deps{}, "doctor", "-o", "json")
	var rep doctor.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err, out)
	}
	if (code == ExitOK) != rep.Ready {
		t.Errorf("exit %d disagrees with ready=%v", code, rep.Ready)
	}
}

func TestDoctorRejectsArgs(t *testing.T) {
	if code, _, _ := execWith(t, Deps{}, "doctor", "extra"); code != ExitError {
		t.Errorf("code=%d", code)
	}
}

type otherHost struct{ doctor.SystemHost }

func (otherHost) OS() string { return "plan9" }
