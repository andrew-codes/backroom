package backend

import (
	"errors"
	"strings"
	"testing"

	"github.com/andrew-codes/backroom/internal/config"
)

func TestCheckDisplay(t *testing.T) {
	sized := config.Display{Width: 800, Height: 600}
	tests := []struct {
		name    string
		d       config.Display
		sizeWhy string
		max     int
		want    string // substring of the error, "" for none
	}{
		{"unset", config.Display{}, "no size", 1, ""},
		{"size ok", sized, "", 1, ""},
		{"size refused", sized, "fixed framebuffer", 1, "fixed framebuffer"},
		{"scale 1 everywhere", config.Display{Scale: 1}, "", 1, ""},
		{"scale 2 refused", config.Display{Scale: 2}, "", 1, "display.scale 2"},
		{"scale 2 ok", config.Display{Scale: 2}, "", 2, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkDisplay("the test driver", tc.d, tc.sizeWhy, tc.max)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrNotSupported) || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "the test driver") {
				t.Errorf("err = %v, want ErrNotSupported containing %q", err, tc.want)
			}
		})
	}
}
