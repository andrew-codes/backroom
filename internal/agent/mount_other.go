//go:build !linux

package agent

import "errors"

func runMount(Request) error { return errors.New("mount is only supported in Linux guests") }
