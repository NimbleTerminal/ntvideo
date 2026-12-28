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
	case "ts0": // its times start at 0 and not, as ffmpeg has it, at 1.4 s
		args = append(args, "-muxdelay", "0", "-f", "mpegts")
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
	frames   chan timedFrame
}

type timedFrame struct {
	ntmediabox.Frame
	at time.Time // when it came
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
	w := &sandboxedWorker{statuses: make(chan ntmediabox.Status, 4096), frames: make(chan timedFrame, 4096)}
	w.c = ntmediabox.NewClientWithGen(conn,
		func(s ntmediabox.Status) {
			select {
			case w.statuses <- s:
			default:
			}
		},
		func(f ntmediabox.Frame) {
			select {
			case w.frames <- timedFrame{f, time.Now()}:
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
	return w.openWith(t, ntmediabox.StreamRequest{})
}

func (w *sandboxedWorker) openWith(t *testing.T, req ntmediabox.StreamRequest) *ntmediabox.Stream {
	t.Helper()
	s, err := w.c.OpenStream(req)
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

// pacedFeed writes a clip as a live source would: at its own pace, and with
// everything that was due during a hold released at once when it ends.
type pacedFeed struct {
	clip            []byte
	seconds         int
	holdAt, holdFor time.Duration
}

// writePaced writes f and ends the stream. Piece i (1/25 s of the clip by
// size, a multiple of 188 bytes) is due i*40 ms after start.
func writePaced(ctx context.Context, s *ntmediabox.Stream, f pacedFeed, start time.Time) error {
	pieces := f.seconds * 25
	for i, off := 0, 0; i < pieces; i++ {
		// Cut by the whole clip's size, so that rounding does not slow the feed.
		end := len(f.clip) * (i + 1) / pieces / 188 * 188
		if i == pieces-1 {
			end = len(f.clip)
		}
		due := time.Duration(i) * 40 * time.Millisecond
		if due >= f.holdAt && due < f.holdAt+f.holdFor {
			due = f.holdAt + f.holdFor
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Until(start.Add(due))):
		}
		if _, err := s.Write(ctx, f.clip[off:end]); err != nil {
			return err
		}
		off = end
	}
	return s.End()
}

// playPaced opens a stream and writes f to it until the test ends. fed gets
// what writePaced returns.
func (w *sandboxedWorker) playPaced(t *testing.T, req ntmediabox.StreamRequest, f pacedFeed) (s *ntmediabox.Stream, start time.Time, fed <-chan error) {
	t.Helper()
	s, start = w.openWith(t, req), time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	result, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		result <- writePaced(ctx, s, f, start)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return s, start, result
}

// lagAt reads statuses of gen until at has passed since start. lag is at less
// the last position; seen has every state reported on the way.
func (w *sandboxedWorker) lagAt(t *testing.T, gen uint64, start time.Time, at time.Duration) (lag time.Duration, seen map[ntmediabox.State]bool) {
	t.Helper()
	deadline := time.After(time.Until(start.Add(at)))
	var last ntmediabox.Status
	seen = map[ntmediabox.State]bool{}
	for {
		select {
		case st := <-w.statuses:
			if st.Gen != gen {
				continue
			}
			last = st
			seen[st.State] = true
			if st.State == ntmediabox.Failed {
				t.Fatalf("failed: %s", st.Err)
			}
		case <-w.c.Dead():
			t.Fatalf("the worker died: %v", w.c.Err())
		case <-deadline:
			return at - last.Position, seen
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
	startSandboxedWorker(t).stallAndRecover(t, clip)
}

// stallAndRecover plays clip as a stream that is not live, with its second
// half late.
func (w *sandboxedWorker) stallAndRecover(t *testing.T, clip []byte) {
	t.Helper()
	half := len(clip) / 2 / 188 * 188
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

// keepsUp fails the test unless the picture is near its feed. Ahead of it means
// that lag is not measured right: libmpv counts a live stream's position by the
// stream's own times, so they have to start at 0 (streamClip's "ts0").
func keepsUp(t *testing.T, lag time.Duration) {
	t.Helper()
	if lag > time.Second || lag < -500*time.Millisecond {
		t.Fatalf("the picture is %s behind", lag)
	}
}

// keepsShowing fails the test unless at least 15 pictures of gen a second have
// come since from. The feeds have 25. The position alone does not tell: it also
// moves with pictures that are taken undrawn.
func (w *sandboxedWorker) keepsShowing(t *testing.T, gen uint64, from time.Time) {
	t.Helper()
	seconds, n := time.Since(from).Seconds(), 0
	for len(w.frames) > 0 {
		if f := <-w.frames; f.Gen == gen && f.at.After(from) {
			n++
		}
	}
	t.Logf("%d pictures in %.1f s", n, seconds)
	if float64(n) < 15*seconds {
		t.Fatalf("only %d pictures in %.1f s", n, seconds)
	}
}

// heldFeed plays 12 s of which the 2 s after the third come late, all at once
// when they are released. lag is how far the picture is behind 3 s after that.
func heldFeed(t *testing.T, req ntmediabox.StreamRequest) (w *sandboxedWorker, s *ntmediabox.Stream, released time.Time, fed <-chan error, lag time.Duration) {
	t.Helper()
	clip := streamClip(t, "ts0", 12, "320x180")
	w = startSandboxedWorker(t)
	s, start, fed := w.playPaced(t, req, pacedFeed{clip, 12, 3 * time.Second, 2 * time.Second})
	lag, seen := w.lagAt(t, s.Gen(), start, 8*time.Second)
	t.Logf("3 s after the hold ended the picture is %s behind", lag)
	if !seen[ntmediabox.Playing] {
		t.Fatalf("never played: %v", seen)
	}
	if req.Live && seen[ntmediabox.Buffering] {
		t.Fatal("a live stream reported Buffering")
	}
	return w, s, start.Add(5 * time.Second), fed, lag
}

func TestMPVLiveStreamCatchesUp(t *testing.T) {
	w, s, released, fed, lag := heldFeed(t, ntmediabox.StreamRequest{Live: true})
	keepsUp(t, lag)
	w.wait(t, s.Gen(), ntmediabox.Ended)
	w.keepsShowing(t, s.Gen(), released)
	if err := <-fed; err != nil {
		t.Fatal(err)
	}
}

// The same feed, not live: it stays behind by what was held. This is the test
// that notices if live leaks into ordinary streams.
func TestMPVStreamNotLiveStaysBehind(t *testing.T) {
	_, _, _, _, lag := heldFeed(t, ntmediabox.StreamRequest{})
	if lag < 2*time.Second {
		t.Fatalf("a stream that is not live caught up: %s behind", lag)
	}
	if lag > 4*time.Second {
		t.Fatalf("the stream does not play on: %s behind", lag)
	}
}

// What came while it was paused is late too.
func TestMPVLiveStreamPausedAndPlayed(t *testing.T) {
	clip := streamClip(t, "ts0", 12, "320x180")
	w := startSandboxedWorker(t)
	s, start, _ := w.playPaced(t, ntmediabox.StreamRequest{Live: true}, pacedFeed{clip: clip, seconds: 12})
	w.lagAt(t, s.Gen(), start, 3*time.Second)
	if err := w.c.Pause(); err != nil {
		t.Fatal(err)
	}
	if _, seen := w.lagAt(t, s.Gen(), start, 5*time.Second); !seen[ntmediabox.Paused] {
		t.Fatalf("never paused: %v", seen)
	}
	played := time.Now()
	if err := w.c.Play(); err != nil {
		t.Fatal(err)
	}
	lag, _ := w.lagAt(t, s.Gen(), start, 8*time.Second)
	t.Logf("3 s after the pause ended the picture is %s behind", lag)
	keepsUp(t, lag)
	w.keepsShowing(t, s.Gen(), played)
}

// Nothing of a live stream is left for the next one in the same worker.
func TestMPVLiveThenNotLive(t *testing.T) {
	first, second := streamClip(t, "ts", 3, "320x180"), streamClip(t, "ts", 6, "320x180")
	w := startSandboxedWorker(t)
	s := w.openWith(t, ntmediabox.StreamRequest{Live: true})
	w.write(t, s, first)
	if err := s.End(); err != nil {
		t.Fatal(err)
	}
	w.wait(t, s.Gen(), ntmediabox.Ended)
	w.stallAndRecover(t, second)
}

// A live feed that stops without an end leaves its last picture and a position
// that stands still, and can be stopped.
func TestMPVLiveFeedThatStops(t *testing.T) {
	clip := streamClip(t, "ts", 12, "320x180")
	w := startSandboxedWorker(t)
	s := w.openWith(t, ntmediabox.StreamRequest{Live: true})
	w.write(t, s, clip[:len(clip)/2/188*188])
	lag, seen := w.lagAt(t, s.Gen(), time.Now(), 2*time.Second)
	if !seen[ntmediabox.Playing] || seen[ntmediabox.Paused] || seen[ntmediabox.Buffering] || seen[ntmediabox.Ended] {
		t.Fatalf("states %v", seen)
	}
	last := 2*time.Second - lag
	t.Logf("the position stands at %s", last)
	for still, over := time.After(time.Second), false; !over; {
		select {
		case st := <-w.statuses: // one comes only when something in it has changed
			if st.Gen == s.Gen() && (st.State != ntmediabox.Playing || st.Position != last) {
				t.Fatalf("the position stood at %s, and then came %+v", last, st)
			}
		case <-w.c.Dead():
			t.Fatalf("the worker died: %v", w.c.Err())
		case <-still:
			over = true
		}
	}
	within(t, 5*time.Second, "Stop", w.c.Stop)
	w.wait(t, w.c.Gen(), ntmediabox.Idle)
}

func TestMPVLiveStreamResizes(t *testing.T) {
	clip := streamClip(t, "ts", 12, "320x180")
	w := startSandboxedWorker(t)
	s, start, _ := w.playPaced(t, ntmediabox.StreamRequest{Live: true}, pacedFeed{clip: clip, seconds: 12})
	w.lagAt(t, s.Gen(), start, 3*time.Second)
	if err := w.c.Resize(80, 45); err != nil {
		t.Fatal(err)
	}
	for deadline := time.After(2 * time.Second); ; {
		select {
		case f := <-w.frames:
			if b := f.Image.Bounds(); f.Gen == s.Gen() && b.Dx() <= 80 && b.Dy() <= 45 {
				return
			}
		case <-w.c.Dead():
			t.Fatalf("the worker died: %v", w.c.Err())
		case <-deadline:
			t.Fatal("no picture of the new size")
		}
	}
}

// libmpv is asked fast only while there is something to play. In this process,
// so that the backend can be looked at.
func TestMPVLiveStreamAsksFastOnlyWhilePlaying(t *testing.T) {
	clip := streamClip(t, "ts", 2, "320x180")
	for name, b := range map[string][]byte{"ended": clip, "failed": bytes.Repeat([]byte("noise"), 1<<14)} {
		t.Run(name, func(t *testing.T) {
			d := NewWorkerDecoder(t.TempDir(), PlayerOptions{}).(*workerDecoder)
			defer d.Close()
			if err := d.LoadStream(ntmediabox.StreamRequest{Live: true}, bytes.NewReader(b)); err != nil {
				t.Fatal(err)
			}
			fast := &d.b.(*mpvBackend).fastAsk
			for _, step := range []struct {
				name string
				do   func() error
				fast bool
			}{{"Play", d.Play, true}, {"Pause", d.Pause, false}, {"a second Play", d.Play, true}} {
				if err := step.do(); err != nil {
					t.Fatal(err)
				}
				if fast.Load() != step.fast {
					t.Fatalf("after %s, asked fast: %v", step.name, !step.fast)
				}
			}
			played := false
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				st, err := d.Status()
				if st.State == ntmediabox.Ended || err != nil {
					if (err != nil) != (name == "failed") {
						t.Fatalf("state %d: %v", st.State, err)
					}
					break
				}
				played = played || st.State == ntmediabox.Playing
				if !fast.Load() {
					t.Fatalf("not asked fast in state %d", st.State)
				}
				if time.Now().After(deadline) {
					t.Fatalf("no end; state %d", st.State)
				}
			}
			if played != (name == "ended") {
				t.Fatalf("played: %v", played)
			}
			if fast.Load() {
				t.Fatal("still asked fast after the end")
			}
			if name == "failed" { // there is nothing left that could end
				if err := d.Play(); err != nil {
					t.Fatal(err)
				}
				if fast.Load() {
					t.Fatal("asked fast again by a Play after the failure")
				}
			}
		})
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
