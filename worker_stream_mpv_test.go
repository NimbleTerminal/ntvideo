//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntmediabox"
)

// streamClip makes a stream of test pictures with a keyframe every second.
func streamClip(t *testing.T, format string, seconds int, size string) []byte {
	t.Helper()
	if os.Getenv("NTVIDEO_TEST_FILE") == "" {
		t.Skip("set NTVIDEO_TEST_FILE")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg makes the test streams")
	}
	out := filepath.Join(t.TempDir(), "clip")
	args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=" + size + ":rate=25", "-t", strconv.Itoa(seconds),
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "25"}
	switch format {
	case "ts":
		args = append(args, "-f", "mpegts")
	case "fmp4":
		args = append(args, "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4")
	}
	if b, err := exec.Command(ffmpeg, append(args, out)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sandboxedWorker drives a real worker process in its real sandbox.
type sandboxedWorker struct {
	c        *ntmediabox.Client
	statuses chan ntmediabox.Status
	frames   chan ntmediabox.Frame
}

func startSandboxedWorker(t *testing.T) *sandboxedWorker {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config{worker: WorkerConfig{WorkerPath: exe, WorkerArgs: []string{testWorkerArg}, StagePath: testSandboxStage(t)}}
	conn, closeHelper, err := defaultWorkerStarter(cfg, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeHelper() })
	w := &sandboxedWorker{statuses: make(chan ntmediabox.Status, 4096), frames: make(chan ntmediabox.Frame, 4096)}
	w.c = ntmediabox.NewClientWithGen(conn,
		func(s ntmediabox.Status) {
			select {
			case w.statuses <- s:
			default:
			}
		},
		func(f ntmediabox.Frame) {
			select {
			case w.frames <- f:
			default:
			}
		})
	t.Cleanup(func() { _ = w.c.Close() })
	for _, err := range []error{w.c.Handshake("video"), w.c.Resize(160, 90)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w *sandboxedWorker) open(t *testing.T) *ntmediabox.Stream {
	t.Helper()
	s, err := w.c.OpenStream(ntmediabox.StreamRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.c.Play(); err != nil {
		t.Fatal(err)
	}
	return s
}

func (w *sandboxedWorker) write(t *testing.T, s *ntmediabox.Stream, b []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := s.Write(ctx, b); err != nil {
		t.Fatalf("Write: %v (client: %v)", err, w.c.Err())
	}
}

func (w *sandboxedWorker) wait(t *testing.T, gen uint64, state ntmediabox.State) ntmediabox.Status {
	t.Helper()
	deadline := time.After(20 * time.Second)
	var last ntmediabox.Status
	for {
		select {
		case last = <-w.statuses:
			if last.Gen != gen {
				continue
			}
			if last.State == state {
				return last
			}
			if last.State == ntmediabox.Failed {
				t.Fatalf("failed: %s", last.Err)
			}
		case <-w.c.Dead():
			t.Fatalf("the worker died: %v", w.c.Err())
		case <-deadline:
			t.Fatalf("no state %d; last status %+v", state, last)
		}
	}
}

func (w *sandboxedWorker) frame(t *testing.T, gen uint64) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case f := <-w.frames:
			if f.Gen == gen {
				return
			}
		case <-deadline:
			t.Fatal("no picture")
		}
	}
}

func TestMPVStreamPlays(t *testing.T) {
	for _, format := range []string{"ts", "fmp4"} {
		t.Run(format, func(t *testing.T) {
			clip := streamClip(t, format, 3, "320x180")
			w := startSandboxedWorker(t)
			s := w.open(t)
			w.write(t, s, clip)
			if err := s.End(); err != nil {
				t.Fatal(err)
			}
			w.frame(t, s.Gen())
			w.wait(t, s.Gen(), ntmediabox.Playing)
			if st := w.wait(t, s.Gen(), ntmediabox.Ended); st.Position < 2500*time.Millisecond || st.Position > 3500*time.Millisecond {
				t.Fatalf("a 3 s stream ended at %s", st.Position)
			}
		})
	}
}

// A late segment is a pause in the picture, not the end of it.
func TestMPVStreamStallRecovers(t *testing.T) {
	clip := streamClip(t, "ts", 6, "320x180")
	half := len(clip) / 2 / 188 * 188
	w := startSandboxedWorker(t)
	s := w.open(t)
	w.write(t, s, clip[:half])
	w.wait(t, s.Gen(), ntmediabox.Playing)
	stalled := w.wait(t, s.Gen(), ntmediabox.Buffering)
	time.Sleep(2 * time.Second)
	w.write(t, s, clip[half:])
	if err := s.End(); err != nil {
		t.Fatal(err)
	}
	w.wait(t, s.Gen(), ntmediabox.Playing)
	if st := w.wait(t, s.Gen(), ntmediabox.Ended); st.Position <= stalled.Position {
		t.Fatalf("stalled at %s and ended at %s", stalled.Position, st.Position)
	}
}

// Stopping or replacing a stream takes effect at once, whatever it is doing,
// and leaves the worker ready for the next one.
func TestMPVStreamStopAndReplace(t *testing.T) {
	clip := streamClip(t, "ts", 3, "320x180")
	w := startSandboxedWorker(t)
	quick := func(gen uint64, state ntmediabox.State) {
		t.Helper()
		start := time.Now()
		w.wait(t, gen, state)
		if d := time.Since(start); d > time.Second {
			t.Fatalf("took %s", d)
		}
	}
	w.open(t) // no byte yet
	time.Sleep(200 * time.Millisecond)
	if err := w.c.Stop(); err != nil {
		t.Fatal(err)
	}
	quick(w.c.Gen(), ntmediabox.Idle)

	s := w.open(t) // stalled after a second of media
	w.write(t, s, clip[:len(clip)/3/188*188])
	w.wait(t, s.Gen(), ntmediabox.Buffering)
	if err := w.c.Stop(); err != nil {
		t.Fatal(err)
	}
	quick(w.c.Gen(), ntmediabox.Idle)

	for range 5 { // replaced while the last one still plays
		s = w.open(t)
		w.write(t, s, clip)
		w.frame(t, s.Gen())
	}
	if err := s.End(); err != nil {
		t.Fatal(err)
	}
	w.wait(t, s.Gen(), ntmediabox.Ended)
}

func TestMPVStreamRespectsPictureLimits(t *testing.T) {
	clip := streamClip(t, "ts", 1, "320x180")
	w := startSandboxedWorker(t)
	s, err := w.c.OpenStream(ntmediabox.StreamRequest{Limits: ntmediabox.Limits{MaxWidth: 100}})
	if err != nil {
		t.Fatal(err)
	}
	w.write(t, s, clip)
	_ = s.End()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case st := <-w.statuses:
			if st.Gen == s.Gen() && st.State == ntmediabox.Failed {
				return
			}
			if st.State == ntmediabox.Ended {
				t.Fatal("played a stream wider than its limit")
			}
		case <-deadline:
			t.Fatal("no refusal")
		}
	}
}

func openDescriptors(t *testing.T) int {
	t.Helper()
	e, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(e)
}

// In this process, so its descriptors and memory can be counted.
func TestMPVStreamLeavesNoDescriptors(t *testing.T) {
	clip := streamClip(t, "ts", 1, "320x180")
	d := NewWorkerDecoder(t.TempDir(), PlayerOptions{}).(*workerDecoder)
	defer d.Close()
	play := func() {
		if err := d.LoadStream(ntmediabox.StreamRequest{}, bytes.NewReader(clip)); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := d.Status(); err != nil {
				t.Fatal(err)
			}
			if pix, _, _, err := d.Frame(160, 90); err != nil {
				t.Fatal(err)
			} else if pix != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no picture")
			}
		}
		if err := d.Unload(); err != nil {
			t.Fatal(err)
		}
	}
	play() // libraries and caches open some of their own
	before := openDescriptors(t)
	for range 20 {
		play()
	}
	if after := openDescriptors(t); after > before {
		t.Fatalf("%d descriptors before 20 streams, %d after", before, after)
	}
}

func residentKiB(t *testing.T) int {
	t.Helper()
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// paced hands out b at the speed it plays.
type paced struct {
	b     []byte
	start time.Time
	rate  float64 // bytes a second
	off   int
}

func (p *paced) Read(out []byte) (int, error) {
	if p.off == len(p.b) {
		return 0, errors.New("the test clip is too short")
	}
	for {
		if n := min(int(time.Since(p.start).Seconds()*p.rate)-p.off, len(p.b)-p.off, len(out)); n > 0 {
			copy(out, p.b[p.off:p.off+n])
			p.off += n
			return n, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// NTVIDEO_TEST_LONG=1 plays three minutes of live video. A stream has no end,
// so what it holds must not grow with what it has played.
func TestMPVStreamLong(t *testing.T) {
	if os.Getenv("NTVIDEO_TEST_LONG") == "" {
		t.Skip("set NTVIDEO_TEST_LONG to play for three minutes")
	}
	const seconds = 200
	clip := streamClip(t, "ts", seconds, "1280x720")
	d := NewWorkerDecoder(t.TempDir(), PlayerOptions{}).(*workerDecoder)
	defer d.Close()
	start := time.Now()
	live := &paced{b: clip, start: start.Add(-6 * time.Second), rate: float64(len(clip)) / seconds}
	if err := d.LoadStream(ntmediabox.StreamRequest{}, live); err != nil {
		t.Fatal(err)
	}
	if err := d.Play(); err != nil {
		t.Fatal(err)
	}
	minute, peak := 0, 0
	var st ntmediabox.Status
	for next := 10 * time.Second; time.Since(start) < 3*time.Minute; time.Sleep(33 * time.Millisecond) {
		var err error
		if st, err = d.Status(); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := d.Frame(640, 360); err != nil {
			t.Fatal(err)
		}
		if at := time.Since(start); at >= next {
			rss := residentKiB(t)
			t.Logf("%3.0f s: at %6.1f s, state %d, %d MiB", at.Seconds(), st.Position.Seconds(), st.State, rss>>10)
			if next == time.Minute {
				minute = rss
			}
			if next > 150*time.Second {
				peak = max(peak, rss)
			}
			next += 10 * time.Second
		}
	}
	if st.State != ntmediabox.Playing || st.Position < 170*time.Second {
		t.Fatalf("after three minutes: %+v", st)
	}
	if peak > minute+32<<10 {
		t.Fatalf("memory grew from %d MiB at one minute to %d MiB", minute>>10, peak>>10)
	}
}
