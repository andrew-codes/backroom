package vzctl

import "testing"

func TestKeyForRune(t *testing.T) {
	cases := []struct {
		r     rune
		code  uint16
		shift bool
	}{{'a', 0, false}, {'A', 0, true}, {'1', 18, false}, {'!', 18, true}, {'_', 27, true}, {'.', 47, false}, {'?', 44, true}, {'\n', 36, false}, {' ', 49, false}, {'"', 39, true}, {':', 41, true}}
	for _, c := range cases {
		k, err := KeyForRune(c.r)
		if err != nil || k.Code != c.code || k.Shift != c.shift {
			t.Errorf("%q: got %+v, %v; want code %d shift %v", c.r, k, err, c.code, c.shift)
		}
	}
	if _, err := KeyForRune('é'); err == nil {
		t.Error("want error for non-US rune")
	}
}

func TestShiftTablesAlign(t *testing.T) {
	if len(shiftedFrom) != len(shiftedTo) {
		t.Fatalf("shift tables differ: %d vs %d", len(shiftedFrom), len(shiftedTo))
	}
}

func TestParseKey(t *testing.T) {
	k, f, err := ParseKey("cmd+shift+q")
	if err != nil || k.Code != 12 || f != ModCommand|ModShift {
		t.Errorf("got %+v %x %v", k, f, err)
	}
	if k, f, err = ParseKey("Return"); err != nil || k.Code != 36 || f != 0 {
		t.Errorf("return: %+v %x %v", k, f, err)
	}
	for _, bad := range []string{"hyper+a", "nonsense", "ctrl+"} {
		if _, _, err := ParseKey(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}
