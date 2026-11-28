package vzctl

import (
	"bytes"
	"net"
	"strings"
	"testing"
)

func TestFrameRoundtrip(t *testing.T) {
	var buf bytes.Buffer
	in := Request{Op: OpInput, Kind: "type", Keys: "hi", X: 3}
	if err := WriteFrame(&buf, in); err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := ReadFrame(&buf, &out); err != nil {
		t.Fatal(err)
	}
	if out.Op != OpInput || out.Keys != "hi" || out.X != 3 {
		t.Errorf("got %+v", out)
	}
}

func TestReadFrameRejectsOversize(t *testing.T) {
	buf := bytes.NewReader([]byte{0xff, 0xff, 0xff, 0xff})
	var r Request
	if err := ReadFrame(buf, &r); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("want too large, got %v", err)
	}
}

func TestReadFrameTruncated(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, Request{Op: OpStatus})
	var r Request
	if err := ReadFrame(bytes.NewReader(buf.Bytes()[:buf.Len()-2]), &r); err == nil {
		t.Fatal("want error on truncated frame")
	}
}

func TestResponseErr(t *testing.T) {
	if err := (Response{OK: true}).Err(); err != nil {
		t.Errorf("ok response: %v", err)
	}
	if err := (Response{Error: "boom"}).Err(); err == nil || err.Error() != "boom" {
		t.Errorf("got %v", err)
	}
	if err := (Response{}).Err(); err == nil {
		t.Error("want generic error")
	}
}

func TestRoundtrip(t *testing.T) {
	c, s := net.Pipe()
	defer c.Close()
	go func() {
		defer s.Close()
		var req Request
		if err := ReadFrame(s, &req); err != nil {
			return
		}
		_ = WriteFrame(s, Response{OK: true, State: req.Op})
	}()
	resp, err := Roundtrip(c, Request{Op: OpStatus})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.State != OpStatus {
		t.Errorf("got %+v", resp)
	}
}

func TestCallMissingSocket(t *testing.T) {
	if _, err := Call(t.TempDir()+"/nope.sock", Request{Op: OpStatus}); err == nil {
		t.Fatal("want dial error")
	}
}

func TestWriteFrameRejectsUnmarshalable(t *testing.T) {
	if err := WriteFrame(&bytes.Buffer{}, make(chan int)); err == nil {
		t.Fatal("want marshal error")
	}
}

func TestReadFrameBadJSON(t *testing.T) {
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0, 3})
	buf.WriteString("{{{")
	var r Request
	if err := ReadFrame(&buf, &r); err == nil {
		t.Fatal("want JSON error")
	}
}

func TestCallAndRoundtripErrors(t *testing.T) {
	if _, err := Call(t.TempDir()+"/none.sock", Request{Op: OpStatus}); err == nil {
		t.Error("dial of a missing socket should fail")
	}
	c, s := net.Pipe()
	_ = s.Close()
	if _, err := Roundtrip(c, Request{Op: OpStatus}); err == nil {
		t.Error("write to a closed peer should fail")
	}
	c2, s2 := net.Pipe()
	go func() {
		var r Request
		_ = ReadFrame(s2, &r)
		_ = s2.Close()
	}()
	if _, err := Roundtrip(c2, Request{Op: OpStatus}); err == nil {
		t.Error("peer that closes before replying should fail")
	}
}
