package backend

import (
	"context"
	"fmt"
	"io"
)

// stub is a Backend whose every operation returns ErrNotImplemented. The
// platform drivers embed it until they gain real implementations.
type stub struct{ name string }

var _ Backend = stub{}

// NewStub returns a Backend whose every operation returns ErrNotImplemented.
func NewStub(name string) Backend { return stub{name: name} }

func (s stub) notImplemented(op string) error {
	return fmt.Errorf("%s backend: %s: %w", s.name, op, ErrNotImplemented)
}

func (s stub) Name() string { return s.name }

func (s stub) Create(context.Context, CreateSpec) (VM, error) {
	return VM{}, s.notImplemented("create")
}
func (s stub) Start(context.Context, string) error  { return s.notImplemented("start") }
func (s stub) Stop(context.Context, string) error   { return s.notImplemented("stop") }
func (s stub) Delete(context.Context, string) error { return s.notImplemented("delete") }
func (s stub) Exec(context.Context, string, ExecRequest) (ExecResult, error) {
	return ExecResult{}, s.notImplemented("exec")
}
func (s stub) ExecStream(context.Context, string, ExecRequest, io.Writer, io.Writer) (int, error) {
	return 0, s.notImplemented("exec")
}
func (s stub) Copy(context.Context, string, CopyRequest) error { return s.notImplemented("copy") }
func (s stub) Snapshot(context.Context, string, string) (Snapshot, error) {
	return Snapshot{}, s.notImplemented("snapshot")
}
func (s stub) Snapshots(context.Context, string) ([]Snapshot, error) {
	return nil, s.notImplemented("snapshot")
}
func (s stub) Restore(context.Context, string, string) error { return s.notImplemented("restore") }
func (s stub) DeleteSnapshot(context.Context, string, string) error {
	return s.notImplemented("snapshot")
}
func (s stub) Clone(context.Context, string, string) (VM, error) {
	return VM{}, s.notImplemented("clone")
}
func (s stub) Status(context.Context, string) (Status, error) {
	return Status{}, s.notImplemented("status")
}
func (s stub) List(context.Context) ([]Status, error) { return nil, s.notImplemented("list") }
func (s stub) Screenshot(context.Context, string) ([]byte, error) {
	return nil, s.notImplemented("screenshot")
}
func (s stub) Input(context.Context, string, InputEvent) error { return s.notImplemented("input") }
func (s stub) Pause(context.Context, string) error             { return s.notImplemented("pause") }
func (s stub) Resume(context.Context, string) error            { return s.notImplemented("resume") }
