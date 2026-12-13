package agent

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestWriteChunkedSplitsIntoBoundedWrites(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 5) // 50 bytes
	var sizes []int
	var got bytes.Buffer
	n, err := writeChunked(func(p []byte) (int, error) {
		sizes = append(sizes, len(p))
		return got.Write(p)
	}, data, 8)
	if err != nil || n != len(data) {
		t.Fatalf("n=%d err=%v, want %d <nil>", n, err, len(data))
	}
	if !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("bytes changed: %q", got.Bytes())
	}
	want := []int{8, 8, 8, 8, 8, 8, 2}
	if len(sizes) != len(want) {
		t.Fatalf("write sizes %v, want %v", sizes, want)
	}
	for i := range want {
		if sizes[i] != want[i] {
			t.Fatalf("write sizes %v, want %v", sizes, want)
		}
	}
}

func TestWriteChunkedPartialWritesContinue(t *testing.T) {
	data := []byte("abcdefghij")
	var got bytes.Buffer
	// The writer takes at most 3 bytes of what it is given.
	n, err := writeChunked(func(p []byte) (int, error) {
		if len(p) > 3 {
			p = p[:3]
		}
		return got.Write(p)
	}, data, 8)
	if err != nil || n != len(data) || got.String() != string(data) {
		t.Fatalf("n=%d err=%v got=%q", n, err, got.String())
	}
}

func TestWriteChunkedStopsOnError(t *testing.T) {
	boom := errors.New("boom")
	calls := 0
	n, err := writeChunked(func(p []byte) (int, error) {
		calls++
		if calls == 2 {
			return 1, boom
		}
		return len(p), nil
	}, make([]byte, 40), 8)
	if !errors.Is(err, boom) || n != 9 || calls != 2 {
		t.Fatalf("n=%d err=%v calls=%d, want 9 boom 2", n, err, calls)
	}
}

func TestWriteChunkedNoProgressIsShortWrite(t *testing.T) {
	n, err := writeChunked(func([]byte) (int, error) { return 0, nil }, []byte("x"), 8)
	if !errors.Is(err, io.ErrShortWrite) || n != 0 {
		t.Fatalf("n=%d err=%v, want 0 ErrShortWrite", n, err)
	}
}

func TestWriteChunkedZeroMaxWritesAtOnce(t *testing.T) {
	var sizes []int
	_, err := writeChunked(func(p []byte) (int, error) { sizes = append(sizes, len(p)); return len(p), nil }, make([]byte, 100), 0)
	if err != nil || len(sizes) != 1 || sizes[0] != 100 {
		t.Fatalf("sizes=%v err=%v, want one write of 100", sizes, err)
	}
}

func TestWriteChunkedEmpty(t *testing.T) {
	n, err := writeChunked(func([]byte) (int, error) { t.Fatal("no write expected"); return 0, nil }, nil, 8)
	if n != 0 || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
}
