//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"bytes"
	"io"
	"os"
	"testing"
	"time"
)

// Nobody reads the second pipe, and writing to it must not be noticed.
func TestStreamAudioWriteNeverWaits(t *testing.T) {
	a := newStreamAudio(false, func(a *streamAudio, pipe *os.File) { <-a.stopping })
	defer a.close()
	block := make([]byte, 64<<10)
	start := time.Now()
	for n := 0; n < 9<<20; n += len(block) {
		if n, err := a.Write(block); n != len(block) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("9 MiB took %s", d)
	}
	if reason, over := a.ended(); !over || reason != "too much sound data waiting" {
		t.Fatalf("ended = %q, %v", reason, over)
	}
	if n := a.waiting(); n != 0 {
		t.Fatalf("%d bytes are still kept", n)
	}
	if _, err := a.Write(block); err != nil || a.waiting() != 0 {
		t.Fatalf("a write after the end: %v, %d bytes kept", err, a.waiting())
	}
}

// All bytes arrive, in order, and the writer may use its buffer again.
func TestStreamAudioPassesBytesOn(t *testing.T) {
	var got bytes.Buffer
	read := make(chan struct{})
	a := newStreamAudio(false, func(a *streamAudio, pipe *os.File) {
		_, _ = io.Copy(&got, pipe)
		close(read)
	})
	defer a.close()
	var want bytes.Buffer
	buf := make([]byte, 1000)
	for i := range 3000 {
		for j := range buf {
			buf[j] = byte(i + j)
		}
		want.Write(buf)
		_, _ = a.Write(buf)
	}
	a.CloseWrite()
	select {
	case <-read:
	case <-time.After(10 * time.Second):
		t.Fatal("the reader never saw the end")
	}
	if !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatalf("%d bytes arrived of %d, or in another order", got.Len(), want.Len())
	}
	if reason, over := a.ended(); over {
		t.Fatalf("ended with %q", reason)
	}
}

// The first reason counts: what follows from it is not news.
func TestStreamAudioEndsOnce(t *testing.T) {
	a := newStreamAudio(false, func(a *streamAudio, pipe *os.File) { <-a.stopping })
	defer a.close()
	a.end("first")
	a.end("second")
	if reason, over := a.ended(); !over || reason != "first" {
		t.Fatalf("ended = %q, %v", reason, over)
	}
}

// close waits for the reader before the read end is closed: until then its
// number must not come to mean another file.
func TestStreamAudioClosesInOrder(t *testing.T) {
	open := make(chan error, 1)
	a := newStreamAudio(false, func(a *streamAudio, pipe *os.File) {
		_, _ = io.Copy(io.Discard, pipe) // returns when the write end is closed
		time.Sleep(50 * time.Millisecond)
		_, err := pipe.Stat()
		open <- err
	})
	_, _ = a.Write(make([]byte, 1<<20))
	a.close()
	select {
	case err := <-open:
		if err != nil {
			t.Fatalf("the read end was closed under its reader: %v", err)
		}
	default:
		t.Fatal("close did not wait for the reader")
	}
	a.close() // twice is fine
}
