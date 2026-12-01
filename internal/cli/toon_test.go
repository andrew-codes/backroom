package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/toon-format/toon-go"

	"github.com/andrew-codes/backroom/internal/image"
)

type toonRow struct {
	Name string `json:"name"`
	Port int    `json:"port"`
	Note string `json:"note,omitempty"`
}

func TestWriteTOONGolden(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"uniform array is tabular", map[string]any{"rows": []toonRow{{"a", 1, ""}, {"b", 2, ""}}},
			"rows[2]{name,port}:\n  a,1\n  b,2\n"},
		{"nested objects keep struct order", struct {
			Zeta  string `json:"zeta"`
			Alpha struct {
				N  int  `json:"n"`
				OK bool `json:"ok"`
			} `json:"alpha"`
		}{Zeta: "z"}, "zeta: z\nalpha:\n  n: 0\n  ok: false\n"},
		{"empty array", map[string]any{"vms": []string{}}, "vms: []\n"},
		{"strings that need quotes", map[string]any{"msg": "a, b", "empty": ""}, "empty: \"\"\nmsg: \"a, b\"\n"},
		{"non-uniform array is a list", map[string]any{"xs": []toonRow{{"a", 1, "n"}, {"b", 2, ""}}},
			"xs[2]:\n  - name: a\n    port: 1\n    note: n\n  - name: b\n    port: 2\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var b bytes.Buffer
			if err := writeTOON(&b, c.in); err != nil {
				t.Fatal(err)
			}
			if b.String() != c.want {
				t.Errorf("got:\n%q\nwant:\n%q", b.String(), c.want)
			}
		})
	}
}

// jsonAndTOON runs args with -o json and -o toon and returns both outputs.
func jsonAndTOON(t *testing.T, d func() Deps, args ...string) (jsonOut, toonOut string, jsonCode, toonCode int) {
	t.Helper()
	jsonCode, jsonOut, _ = execWith(t, d(), append([]string{"-o", "json"}, args...)...)
	toonCode, toonOut, _ = execWith(t, d(), append([]string{"-o", "toon"}, args...)...)
	return
}

// TestTOONMatchesJSON decodes the TOON output with the reference decoder and
// checks it is the same data the json format prints.
func TestTOONMatchesJSON(t *testing.T) {
	f := newFake()
	f.exec.Stdout, f.exec.Stderr, f.exec.ExitCode = []byte("out\n"), []byte("err"), 3
	cfg := writeConfig(t, validYAML)
	deps := func() Deps { return f.deps(t, image.Store{Root: t.TempDir()}) }
	cases := [][]string{
		{"version"},
		{"config", "validate", "-c", cfg},
		{"ls"},
		{"image", "ls"},
		{"doctor"},
		{"exec", "demo", "--", "x"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			jo, to, jc, tc := jsonAndTOON(t, deps, args...)
			if jc != tc {
				t.Fatalf("exit codes differ: json %d toon %d", jc, tc)
			}
			var want any
			if err := json.Unmarshal([]byte(jo), &want); err != nil {
				t.Fatalf("json: %v\n%s", err, jo)
			}
			got, err := toon.DecodeString(to)
			if err != nil {
				t.Fatalf("toon decode: %v\n%s", err, to)
			}
			if !reflect.DeepEqual(normalizeDecoded(got), want) {
				t.Errorf("toon != json\ntoon: %s\njson: %s", to, jo)
			}
		})
	}
}

// normalizeDecoded converts toon.Object values, if any, to plain maps.
func normalizeDecoded(v any) any {
	switch x := v.(type) {
	case toon.Object:
		m := map[string]any{}
		for _, f := range x.Fields {
			m[f.Key] = normalizeDecoded(f.Value)
		}
		return m
	case map[string]any:
		for k, e := range x {
			x[k] = normalizeDecoded(e)
		}
		return x
	case []any:
		for i, e := range x {
			x[i] = normalizeDecoded(e)
		}
		return x
	}
	return v
}

func TestExecTOONReportsExitCode(t *testing.T) {
	f := &streamFake{fakeBackend: newFake(), script: func(_ context.Context, stdout, stderr io.Writer) (int, error) {
		_, _ = stdout.Write([]byte("o"))
		_, _ = stderr.Write([]byte("e"))
		return 2, nil
	}}
	var out, errb bytes.Buffer
	code := run([]string{"-o", "toon", "exec", "demo", "--", "x"}, f.deps(t, &out, &errb))
	if want := "exit_code: 2\nstderr: e\nstdout: o\n"; code != 2 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

func TestErrorBodyTOON(t *testing.T) {
	code, out, errOut := exec(t, "-o", "toon", "config", "validate", "-c", writeConfig(t, "version: 1\n"))
	if code != ExitError || out != "" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	v, err := toon.DecodeString(errOut)
	if err != nil {
		t.Fatalf("decode %q: %v", errOut, err)
	}
	body := normalizeDecoded(v).(map[string]any)["error"].(map[string]any)
	if body["code"] != codeInvalidConfig || body["message"] == "" {
		t.Errorf("body = %v", body)
	}
	if _, ok := body["details"].([]any); !ok {
		t.Errorf("details missing: %q", errOut)
	}

	code, _, errOut = exec(t, "-o", "toon", "status", "nope")
	if code != ExitNotImplemented || !strings.HasPrefix(errOut, "error:\n  code: not_implemented\n") {
		t.Errorf("code=%d err=%q", code, errOut)
	}
}

func TestOutputFlagAcceptsTOONAndRejectsOthers(t *testing.T) {
	if code, _, _ := exec(t, "-o", "toon", "version"); code != ExitOK {
		t.Errorf("toon rejected: %d", code)
	}
	code, _, errOut := exec(t, "-o", "yaml", "version")
	if code != ExitError || errOut != "error: invalid --output \"yaml\": want text, json or toon\n" {
		t.Errorf("code=%d err=%q", code, errOut)
	}
}

func TestTTYRejectsTOON(t *testing.T) {
	code, _, errOut := exec(t, "-o", "toon", "exec", "-t", "demo", "--", "x")
	if code != ExitError || !strings.Contains(errOut, "--tty cannot be combined with --output toon") {
		t.Errorf("code=%d err=%q", code, errOut)
	}
}
