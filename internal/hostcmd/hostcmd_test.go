package hostcmd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestErrorFormatAndOutput(t *testing.T) {
	cause := errors.New("exit status 1")
	err := error(&Error{Cmd: "VBoxManage", Args: []string{"list", "vms"}, Output: " boom\n", Err: cause})
	if got := err.Error(); got != "VBoxManage list vms: exit status 1: boom" {
		t.Errorf("Error() = %q", got)
	}
	if !errors.Is(err, cause) {
		t.Error("Error must unwrap")
	}
	if Output(err) != " boom\n" || Output(errors.New("x")) != "" {
		t.Errorf("Output = %q", Output(err))
	}
	if got := (&Error{Cmd: "x", Err: cause}).Error(); got != "x : exit status 1" {
		t.Errorf("no output: %q", got)
	}
}

func TestExecRunner(t *testing.T) {
	ctx := context.Background()
	out, err := ExecRunner{}.Run(ctx, "go", "env", "GOOS")
	if err != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("out = %q, %v", out, err)
	}
	_, err = ExecRunner{}.Run(ctx, "go", "no-such-subcommand")
	var ce *Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Output, "unknown command") {
		t.Fatalf("err = %v", err)
	}
	if _, err := (ExecRunner{}).Run(ctx, "backroom-no-such-tool"); err == nil {
		t.Error("a missing tool must fail")
	}
	cctx, cancel := context.WithTimeout(ctx, time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	if _, err := (ExecRunner{}).Run(cctx, "go", "version"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled run err = %v", err)
	}
}

func TestFind(t *testing.T) {
	exists := map[string]bool{"/opt/tool": true, "/custom/tool": true}
	env := map[string]string{}
	f := Finder{
		LookPath: func(n string) (string, error) {
			if n == "onpath" {
				return "/bin/onpath", nil
			}
			return "", errors.New("no")
		},
		Exists: func(p string) bool { return exists[p] },
		Getenv: func(k string) string { return env[k] },
	}
	if p, err := f.Find("TOOL", "onpath", []string{"/opt/tool"}); err != nil || p != "/bin/onpath" {
		t.Errorf("PATH: %q, %v", p, err)
	}
	if p, err := f.Find("TOOL", "tool", []string{"/nope", "/opt/tool"}); err != nil || p != "/opt/tool" {
		t.Errorf("install location: %q, %v", p, err)
	}
	env["TOOL"] = "/custom/tool"
	if p, err := f.Find("TOOL", "onpath", nil); err != nil || p != "/custom/tool" {
		t.Errorf("override: %q, %v", p, err)
	}
	env["TOOL"] = "/gone"
	if _, err := f.Find("TOOL", "onpath", nil); err == nil || !strings.Contains(err.Error(), "TOOL=/gone") {
		t.Errorf("bad override: %v", err)
	}
	delete(env, "TOOL")
	if _, err := f.Find("TOOL", "tool", []string{"/nope"}); err == nil || !strings.Contains(err.Error(), "set TOOL") {
		t.Errorf("not found: %v", err)
	}
}
