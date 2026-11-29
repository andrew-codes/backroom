package cli

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
)

func TestRemoteChanCommandIsHiddenAndChecksItsArguments(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Execute([]string{"--help"}, &out, &errb); code != ExitOK || strings.Contains(out.String(), "__remotechan") {
		t.Errorf("the helper shows in --help (code %d):\n%s", code, out.String())
	}
	if runtime.GOOS == "windows" {
		return // the helper exists only on Linux and macOS hosts
	}
	out.Reset()
	errb.Reset()
	if code := Execute([]string{"__remotechan"}, &out, &errb); code != ExitError || !strings.Contains(errb.String(), "required") {
		t.Errorf("no args: code=%d err=%q", code, errb.String())
	}
}
