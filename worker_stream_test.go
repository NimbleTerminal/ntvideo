package ntvideo

import (
	"bytes"
	"errors"
	"io"
	"os"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"nimbleterminal.dev/ntmediabox"
)

// pipeBackend stands in for libmpv: like it, it reads the pipe on a thread of
// its own, which Close waits for.
type pipeBackend struct {
	stubWorkerInnerBackend
	pipe *os.File
	read bool // whether to read at all
	got  bytes.Buffer
	done chan struct{}
}

func (b *pipeBackend) Load(s Source) error {
	b.done = make(chan struct{})
	go func() {
		defer close(b.done)
		if b.read {
			_, _ = io.Copy(&b.got, b.pipe)
		}
	}()
	b.record("load")
	return nil
}

func (b *pipeBackend) Close() error {
	<-b.done
	if _, err := b.pipe.Stat(); err != nil {
		b.record("pipe closed too early")
	}
	b.record("close")
	return nil
}

func skipWithoutStreams(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "js" || runtime.GOOS == "windows" {
		t.Skip("streams need macOS or Linux")
	}
}

// streamRig is a workerDecoder over a pipeBackend.
func streamRig(t *testing.T, read bool) (*workerDecoder, *pipeBackend) {
	t.Helper()
	skipWithoutStreams(t)
	b := &pipeBackend{read: read}
	d := &workerDecoder{dir: t.TempDir(), create: func(c config) (backend, error) {
		b.cfg, b.pipe = c, c.stream
		return b, nil
	}}
	return d, b
}

func within(t *testing.T, limit time.Duration, what string, f func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(limit):
		t.Fatalf("%s did not return within %s", what, limit)
	}
}

func TestLoadStreamDeliversEverythingThenEOF(t *testing.T) {
	d, b := streamRig(t, true)
	want := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB, many pipes full
	if err := d.LoadStream(ntmediabox.StreamRequest{}, bytes.NewReader(want)); err != nil {
		t.Fatal(err)
	}
	within(t, 5*time.Second, "the end of the stream", func() error { <-b.done; return nil })
	if !bytes.Equal(b.got.Bytes(), want) {
		t.Fatalf("the backend read %d bytes of %d", b.got.Len(), len(want))
	}
	within(t, time.Second, "Close", d.Close)
	if !b.hasOp("close") || b.hasOp("pipe closed too early") {
		t.Fatalf("ops %v", b.ops)
	}
	if _, err := b.pipe.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the read end is still open: %v", err)
	}
}

func TestLoadStreamConfiguresTheBackend(t *testing.T) {
	d, b := streamRig(t, true)
	d.opts.Limits = Limits{MaxWidth: 1000, MaxHeight: 1000, MaxPixels: 500_000}
	err := d.LoadStream(ntmediabox.StreamRequest{Limits: ntmediabox.Limits{MaxWidth: 640, MaxHeight: 2000}}, bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	c := b.cfg
	if !c.disableAudio || !c.disableHW || c.autoplay || c.loop {
		t.Fatalf("config %+v", c)
	}
	if c.limits.MaxWidth != 640 || c.limits.MaxHeight != 1000 || c.limits.MaxPixels != 500_000 {
		t.Fatalf("limits %+v", c.limits)
	}
}

func TestLoadStreamPassesLive(t *testing.T) {
	for _, live := range []bool{true, false} {
		d, b := streamRig(t, true)
		if err := d.LoadStream(ntmediabox.StreamRequest{Live: live}, bytes.NewReader(nil)); err != nil {
			t.Fatal(err)
		}
		if b.cfg.live != live {
			t.Errorf("live %v reached the backend as %v", live, b.cfg.live)
		}
		d.Close()
	}
}

func TestLiveOptionsKeepTheRestrictions(t *testing.T) {
	if got := streamOptionsFor(false); !slices.Equal(got, streamOptions) {
		t.Fatalf("a stream that is not live: %v", got)
	}
	want := slices.Concat(streamOptions, [][2]string{
		{"demuxer-lavf-probe-info", "nostreams"},
		{"demuxer-lavf-analyzeduration", "0.1"},
		{"demuxer-lavf-o", "protocol_whitelist=file,fflags=+nobuffer"},
		{"cache-pause", "no"},
		{"video-latency-hacks", "yes"},
		{"vd-lavc-threads", "1"},
		{"untimed", "yes"},
	})
	if got := streamOptionsFor(true); !slices.Equal(got, want) {
		t.Fatalf("a live stream: %v", got)
	}
}

// blockedReader never has anything to say until the test ends.
type blockedReader struct{ end chan struct{} }

func (r blockedReader) Read([]byte) (int, error) { <-r.end; return 0, io.ErrClosedPipe }

// endless always has more.
type endless struct{ reads *atomic.Int64 }

func (r endless) Read(p []byte) (int, error) { r.reads.Add(1); return len(p), nil }

// Whatever the stream is doing, the player must let go of it at once.
func TestStreamTeardownDoesNotHang(t *testing.T) {
	end := make(chan struct{})
	defer close(end)
	var reads atomic.Int64
	for name, tc := range map[string]struct {
		r    io.Reader
		read bool
	}{
		"before the first byte": {blockedReader{end}, true},
		"with the pipe full":    {endless{&reads}, false},
		"while bytes flow":      {endless{&reads}, true},
	} {
		for how, stop := range map[string]func(*workerDecoder) error{
			"unload": (*workerDecoder).Unload,
			"close":  (*workerDecoder).Close,
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				d, b := streamRig(t, tc.read)
				if err := d.LoadStream(ntmediabox.StreamRequest{}, tc.r); err != nil {
					t.Fatal(err)
				}
				time.Sleep(20 * time.Millisecond)
				within(t, time.Second, how, func() error { return stop(d) })
				if b.hasOp("pipe closed too early") {
					t.Fatal("the pipe closed under the backend")
				}
			})
		}
	}
	// No pump outlives its stream.
	for deadline := time.Now().Add(5 * time.Second); ; {
		before := reads.Load()
		time.Sleep(50 * time.Millisecond)
		if reads.Load() == before {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a stopped stream is still being read")
		}
	}
}

func TestNextLoadReplacesTheStream(t *testing.T) {
	d, first := streamRig(t, true)
	if err := d.LoadStream(ntmediabox.StreamRequest{}, blockedReader{make(chan struct{})}); err != nil {
		t.Fatal(err)
	}
	var second config
	d.create = func(c config) (backend, error) { second = c; return &stubWorkerInnerBackend{}, nil }
	within(t, time.Second, "Load", func() error { return d.Load(ntmediabox.OpenRequest{Name: "clip.mp4"}) })
	if !first.hasOp("close") || second.stream != nil {
		t.Fatalf("ops %v, stream %v", first.ops, second.stream)
	}
	if _, err := first.pipe.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the read end is still open: %v", err)
	}
}

func TestLoadStreamReleasesThePipeOnFailure(t *testing.T) {
	skipWithoutStreams(t)
	var pipe *os.File
	broken := errors.New("no library")
	d := &workerDecoder{dir: t.TempDir(), create: func(c config) (backend, error) { pipe = c.stream; return nil, broken }}
	if err := d.LoadStream(ntmediabox.StreamRequest{}, bytes.NewReader(nil)); !errors.Is(err, broken) {
		t.Fatalf("LoadStream = %v", err)
	}
	if _, err := pipe.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the read end is still open: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.LoadStream(ntmediabox.StreamRequest{}, bytes.NewReader(nil)); !errors.Is(err, ErrClosed) {
		t.Fatalf("LoadStream after Close = %v", err)
	}
}

// Only the worker makes fd:// addresses, from a pipe it owns.
func TestPublicSourcesCannotNameADescriptor(t *testing.T) {
	for _, url := range []string{"fd://3", "fdclose://3", "FD://3"} {
		if _, err := validateLocalFile(url, Limits{}); err == nil {
			t.Errorf("%s was accepted", url)
		}
	}
	d := &workerDecoder{dir: t.TempDir(), create: func(config) (backend, error) { return &stubWorkerInnerBackend{}, nil }}
	if err := d.Load(ntmediabox.OpenRequest{Name: "fd://3"}); err == nil {
		t.Error("the worker accepted fd://3 as a file name")
	}
}

func TestWorkerDecoderTakesStreams(t *testing.T) {
	var d any = NewWorkerDecoder(t.TempDir(), PlayerOptions{})
	if _, ok := d.(ntmediabox.StreamDecoder); !ok {
		t.Fatal("the worker decoder is not a StreamDecoder")
	}
	if !slices.Contains(streamOptions, [2]string{"demuxer-max-bytes", "32MiB"}) {
		t.Fatal("the demuxer's memory is not bounded")
	}
}
