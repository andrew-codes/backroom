package input

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseKey(t *testing.T) {
	tests := map[string]Press{
		"enter":           {Key: "enter"},
		"Return":          {Key: "enter"},
		"ctrl+c":          {Key: "c", Mods: []string{"ctrl"}},
		"ctrl+alt+delete": {Key: "delete", Mods: []string{"ctrl", "alt"}},
		"alt+ctrl+DEL":    {Key: "delete", Mods: []string{"ctrl", "alt"}},
		"cmd+q":           {Key: "q", Mods: []string{"super"}},
		"shift+tab":       {Key: "tab", Mods: []string{"shift"}},
		"F5":              {Key: "f5"},
		"A":               {Key: "a"},
		"ctrl++":          {Key: "=", Mods: []string{"shift", "ctrl"}},
		"esc":             {Key: "escape"},
	}
	for spec, want := range tests {
		got, err := ParseKey(spec)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseKey(%q) = %+v, %v; want %+v", spec, got, err, want)
		}
	}
	for _, spec := range []string{"", "  ", "hyper+a", "f13", "f0", "nope", "ctrl+é", "ctrl+"} {
		if _, err := ParseKey(spec); err == nil {
			t.Errorf("ParseKey(%q) should fail", spec)
		}
	}
}

func TestForRune(t *testing.T) {
	tests := map[rune]Press{
		'a': {Key: "a"}, 'Z': {Key: "z", Mods: []string{"shift"}}, '7': {Key: "7"},
		'!': {Key: "1", Mods: []string{"shift"}}, '>': {Key: ".", Mods: []string{"shift"}},
		'~': {Key: "`", Mods: []string{"shift"}}, '_': {Key: "-", Mods: []string{"shift"}},
		'/': {Key: "/"}, '\n': {Key: "enter"}, '\t': {Key: "tab"}, ' ': {Key: "space"},
		'"': {Key: "'", Mods: []string{"shift"}}, '|': {Key: "\\", Mods: []string{"shift"}},
	}
	for r, want := range tests {
		got, err := ForRune(r)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ForRune(%q) = %+v, %v; want %+v", r, got, err, want)
		}
	}
	if _, err := ForRune('é'); err == nil || !strings.Contains(err.Error(), "US keyboard") {
		t.Errorf("ForRune(é) err = %v", err)
	}
}

func TestText(t *testing.T) {
	ps, err := Text("Hi!\n")
	if err != nil || len(ps) != 4 || ps[0].Key != "h" || ps[2].Key != "1" || ps[3].Key != "enter" {
		t.Fatalf("Text = %+v, %v", ps, err)
	}
	if _, err := Text("ok é"); err == nil {
		t.Error("Text with a non-US rune should fail")
	}
}

func TestValidButton(t *testing.T) {
	for _, b := range []string{"", "left", "right", "middle"} {
		if !ValidButton(b) {
			t.Errorf("ValidButton(%q) = false", b)
		}
	}
	if ValidButton("back") {
		t.Error("ValidButton(back) = true")
	}
}
