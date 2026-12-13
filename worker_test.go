package ntvideo

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/ntmediabox"
)

const testWorkerArg = "--ntvideo-test-worker"

func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == testHeadlessArg {
		runHeadlessTestTool(os.Args[2:])
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == testWorkerArg {
		if err := ServeWorker(ntmediabox.WorkerConn(), os.Args[2], PlayerOptions{}); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type stubWorkerInnerBackend struct {
	mu            sync.Mutex
	ops           []string
	source        Source
	cfg           config
	status        Status
	overlay       bool
	frame         image.Image
	lastFrameSize [2]int
}

func (b *stubWorkerInnerBackend) record(op string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ops = append(b.ops, op)
}

func (b *stubWorkerInnerBackend) hasOp(op string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Contains(b.ops, op)
}

func (b *stubWorkerInnerBackend) Load(s Source) error {
	b.mu.Lock()
	b.source = s
	b.status = Status{
		State:       Paused,
		CurrentTime: 0,
		Duration:    10 * time.Second,
		CaptionText: "initial line",
		CaptionTracks: []Track{
			{ID: "1", Label: "Embedded", Language: "en", Kind: "subtitles", Selected: false},
			{ID: "2", Label: "Sidecar", Language: "en", Kind: "subtitles", Selected: true},
		},
	}
	b.status.captionFiles = map[string]string{"1": ""}
	if len(s.Captions) > 0 {
		b.status.captionFiles["2"] = s.Captions[0].Source
	}
	img := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	b.frame = img
	b.mu.Unlock()
	b.record("load")
	return nil
}

func (b *stubWorkerInnerBackend) Play() error {
	b.mu.Lock()
	b.status.State = Playing
	b.mu.Unlock()
	b.record("play")
	return nil
}

func (b *stubWorkerInnerBackend) Pause() error {
	b.mu.Lock()
	b.status.State = Paused
	b.mu.Unlock()
	b.record("pause")
	return nil
}

func (b *stubWorkerInnerBackend) Seek(t time.Duration) error {
	b.mu.Lock()
	b.status.CurrentTime = t
	img := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 99, G: 88, B: 77, A: 255})
	b.frame = img
	b.mu.Unlock()
	b.record("seek")
	return nil
}

func (b *stubWorkerInnerBackend) SetVolume(float64) error { return nil }
func (b *stubWorkerInnerBackend) SetMuted(bool) error     { return nil }

func (b *stubWorkerInnerBackend) SelectTrack(kind, id string) error {
	b.mu.Lock()
	for i := range b.status.CaptionTracks {
		b.status.CaptionTracks[i].Selected = b.status.CaptionTracks[i].ID == id
	}
	b.mu.Unlock()
	b.record("track:" + kind + ":" + id)
	return nil
}

func (b *stubWorkerInnerBackend) setCaptionOverlay(enabled bool) error {
	b.mu.Lock()
	b.overlay = enabled
	b.mu.Unlock()
	if enabled {
		b.record("overlay:on")
	} else {
		b.record("overlay:off")
	}
	return nil
}

func (b *stubWorkerInnerBackend) Layout(CellRect, bool) error { return nil }
func (b *stubWorkerInnerBackend) SetFit(FitMode) error        { return nil }

func (b *stubWorkerInnerBackend) Poll() (Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.status
	s.CaptionTracks = slices.Clone(b.status.CaptionTracks)
	return s, nil
}

func (b *stubWorkerInnerBackend) Frame(w, h int) (image.Image, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastFrameSize = [2]int{w, h}
	img := b.frame
	b.frame = nil
	return img, nil
}

func (b *stubWorkerInnerBackend) Close() error {
	b.record("close")
	return nil
}

func TestWorkerDecoderRefusesNonBareNames(t *testing.T) {
	d := NewWorkerDecoder(t.TempDir(), PlayerOptions{})
	defer d.Close()
	for _, bad := range []string{"", ".", "..", "../clip.mp4", "/etc/passwd", "a/b", `a\b`, "-flag", "a:b", "a\x00b", "a\nb", strings.Repeat("x", 256), string([]byte{255})} {
		if err := d.Load(ntmediabox.OpenRequest{Name: bad}); err == nil || !strings.Contains(err.Error(), "bad media name") {
			t.Errorf("Load(Name=%q) = %v, want bad media name", bad, err)
		}
		if err := d.Load(ntmediabox.OpenRequest{
			Name:     "video.mp4",
			Captions: []ntmediabox.Caption{{Name: bad}},
		}); err == nil || !strings.Contains(err.Error(), "bad caption name") {
			t.Errorf("Load(Caption=%q) = %v, want bad caption name", bad, err)
		}
	}
}

func TestWorkerBackendRoundTripAndCues(t *testing.T) {
	if runtime.GOOS == "js" {
		t.Skip("native worker backend is not used on js/wasm")
	}
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "sample.mp4")
	if err := os.WriteFile(videoPath, []byte("fake-mp4-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	srtPath := filepath.Join(dir, "sample.srt")
	srtData := "1\n00:00:01,000 --> 00:00:04,000\nhello from sidecar\n"
	if err := os.WriteFile(srtPath, []byte(srtData), 0o600); err != nil {
		t.Fatal(err)
	}

	inner := &stubWorkerInnerBackend{}
	var stagedDir string
	cfg := config{
		volume:               1,
		muted:                true,
		captionEvents:        true,
		nativeCaptionOverlay: true,
		useWorker:            true,
		workerStart: func(_ config, mediaDir, _ string) (io.ReadWriteCloser, func() error, error) {
			stagedDir = mediaDir
			a, b := net.Pipe()
			dec := &workerDecoder{
				dir:  mediaDir,
				opts: PlayerOptions{DisableHardwareDecoding: true, DisableAudio: true},
				create: func(c config) (backend, error) {
					inner.mu.Lock()
					inner.cfg = c
					inner.mu.Unlock()
					return inner, nil
				},
			}
			go serveWorker(b, mediaDir, func(kind string) (ntmediabox.Decoder, error) {
				return dec, nil
			})
			return a, func() error {
				_ = a.Close()
				return b.Close()
			}, nil
		},
	}

	wb, err := createBackend(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer wb.Close()

	err = wb.Load(Source{
		URL: videoPath,
		Captions: []Caption{
			{Source: srtPath, Label: "Sidecar", Language: "en", Default: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify staging directory has symlinked/linked video.mp4 and copied sub-0.srt.
	if _, err := os.Stat(filepath.Join(stagedDir, "video.mp4")); err != nil {
		t.Fatalf("staged video missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stagedDir, "sub-0.srt")); err != nil {
		t.Fatalf("staged sidecar missing: %v", err)
	}

	// Poll until initial paused status and frame arrive.
	deadline := time.Now().Add(2 * time.Second)
	var gotStatus Status
	var gotFrame image.Image
	for time.Now().Before(deadline) {
		s, err := wb.Poll()
		if err != nil {
			t.Fatal(err)
		}
		f, err := wb.Frame(320, 180)
		if err != nil {
			t.Fatal(err)
		}
		if f != nil {
			gotFrame = f
		}
		if s.State == Paused && s.Duration == 10*time.Second && gotFrame != nil {
			gotStatus = s
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if gotFrame == nil || gotStatus.State != Paused {
		t.Fatalf("did not receive initial paused frame and status: frame=%v status=%+v", gotFrame, gotStatus)
	}
	if !gotStatus.CaptionCuesAvailable || gotStatus.cueData == nil || gotStatus.cueData.timeline == nil {
		t.Fatalf("expected sidecar cue timeline to be attached: %+v", gotStatus)
	}
	if gotStatus.CaptionText != "initial line" {
		t.Fatalf("CaptionText = %q, want %q", gotStatus.CaptionText, "initial line")
	}

	// Exercise Play, Seek, SelectTrack, and setCaptionOverlay.
	if err := wb.Play(); err != nil {
		t.Fatal(err)
	}
	if err := wb.Seek(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := wb.SelectTrack("captions", "1"); err != nil {
		t.Fatal(err)
	}
	if ov, ok := wb.(interface{ setCaptionOverlay(bool) error }); ok {
		if err := ov.setCaptionOverlay(false); err != nil {
			t.Fatal(err)
		}
	}

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s, err := wb.Poll()
		if err != nil {
			t.Fatal(err)
		}
		if s.CurrentTime == 2*time.Second && len(s.CaptionTracks) == 2 && s.CaptionTracks[0].Selected {
			// Track 1 is embedded (not a sidecar), so CaptionCuesAvailable must be false.
			if s.CaptionCuesAvailable {
				t.Fatalf("embedded track should not report sidecar cue timeline: %+v", s)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if err := wb.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stagedDir); !os.IsNotExist(err) {
		t.Fatalf("expected staging directory %s to be removed on Close, stat err = %v", stagedDir, err)
	}
}

func TestWorkerBackendHelperDeathReportsFailed(t *testing.T) {
	if runtime.GOOS == "js" {
		t.Skip("native worker backend is not used on js/wasm")
	}
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "sample.mp4")
	if err := os.WriteFile(videoPath, []byte("fake-mp4-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	var remoteEnd net.Conn
	closedCount := make(chan struct{}, 1)
	cfg := config{
		useWorker: true,
		workerStart: func(_ config, mediaDir, _ string) (io.ReadWriteCloser, func() error, error) {
			a, b := net.Pipe()
			remoteEnd = b
			inner := &stubWorkerInnerBackend{}
			dec := &workerDecoder{
				dir:    mediaDir,
				create: func(config) (backend, error) { return inner, nil },
			}
			go serveWorker(b, mediaDir, func(string) (ntmediabox.Decoder, error) { return dec, nil })
			return &workerConn{ReadWriteCloser: a, stderr: func() string { return "decoder startup denied" }}, func() error {
				select {
				case closedCount <- struct{}{}:
				default:
				}
				return a.Close()
			}, nil
		},
	}

	wb, err := createBackend(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer wb.Close()
	if err := wb.Load(Source{URL: videoPath}); err != nil {
		t.Fatal(err)
	}
	_ = remoteEnd.Close() // simulate sudden helper death

	select {
	case <-closedCount:
	case <-time.After(2 * time.Second):
		t.Fatal("expected closeFn to be called automatically when helper dies")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s, err := wb.Poll()
		if s.State == Failed && err != nil {
			if !strings.Contains(err.Error(), "decoder startup denied") {
				t.Fatalf("missing worker diagnostics: %v", err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected Poll to report Failed after worker death")
}

func TestWorkerBackendReloadResetsGenerationAndStatus(t *testing.T) {
	if runtime.GOOS == "js" {
		t.Skip("native worker backend is not used on js/wasm")
	}
	dir := t.TempDir()
	videoPath := filepath.Join(dir, "sample.mp4")
	if err := os.WriteFile(videoPath, []byte("fake-mp4-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	var pollDuringHandshake State
	var wb backend
	callNum := 0
	cfg := config{
		useWorker: true,
		workerStart: func(_ config, mediaDir, _ string) (io.ReadWriteCloser, func() error, error) {
			callNum++
			a, b := net.Pipe()
			n := callNum
			inner := &stubWorkerInnerBackend{}
			dec := &workerDecoder{
				dir:    mediaDir,
				create: func(config) (backend, error) { return inner, nil },
			}
			go serveWorker(b, mediaDir, func(string) (ntmediabox.Decoder, error) {
				if n == 2 {
					st, _ := wb.Poll()
					pollDuringHandshake = st.State
				}
				return dec, nil
			})
			return a, func() error { return a.Close() }, nil
		},
	}

	var err error
	wb, err = createBackend(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer wb.Close()

	if err := wb.Load(Source{URL: videoPath}); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if st, _ := wb.Poll(); st.State == Paused {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for range 5 {
		_ = wb.Seek(time.Second)
	}
	if err := wb.Load(Source{URL: videoPath}); err != nil {
		t.Fatal(err)
	}
	if pollDuringHandshake != Loading {
		t.Fatalf("Poll() during second Load handshake returned %v, want Loading", pollDuringHandshake)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		s, err := wb.Poll()
		if err != nil {
			t.Fatal(err)
		}
		if s.State == Paused && s.Duration == 10*time.Second {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s, _ := wb.Poll()
	t.Fatalf("second Load dropped Gen=1 status; Poll() = %+v", s)
}

func TestMPVWorkerPlayback(t *testing.T) { testMPVWorkerPlayback(t, "") }

func testMPVWorkerPlayback(t *testing.T, libraryPath string) {
	if runtime.GOOS == "js" {
		t.Skip("native worker backend is not used on js/wasm")
	}
	source := os.Getenv("NTVIDEO_TEST_FILE")
	if source == "" {
		t.Skip("set NTVIDEO_TEST_FILE")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}

	stagePath := testSandboxStage(t)

	srtPath := filepath.Join(t.TempDir(), "sub.srt")
	if err := os.WriteFile(srtPath, []byte("1\n00:00:00,000 --> 00:00:03,000\nsandboxed subtitle\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	wcfg := WorkerConfig{
		WorkerPath:       exe,
		WorkerArgs:       []string{testWorkerArg},
		StagePath:        stagePath,
		AllowUnsandboxed: runtime.GOOS == "windows",
	}
	cfg := config{
		libraryPath:          libraryPath,
		volume:               1,
		muted:                true,
		captionEvents:        true,
		nativeCaptionOverlay: true,
		useWorker:            true,
		worker:               wcfg,
	}
	wb, err := createBackend(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer wb.Close()

	if err := wb.Load(Source{
		URL:      source,
		Captions: []Caption{{Source: srtPath, Label: "English", Language: "en", Default: true}},
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	var gotFrame image.Image
	var gotStatus Status
	for time.Now().Before(deadline) {
		s, err := wb.Poll()
		if err != nil {
			t.Fatalf("Poll failed: %v", err)
		}
		f, err := wb.Frame(320, 180)
		if err != nil {
			t.Fatalf("Frame failed: %v", err)
		}
		if f != nil {
			gotFrame = f
		}
		if s.State == Paused && s.Duration > 0 && gotFrame != nil && len(s.CaptionTracks) > 0 {
			gotStatus = s
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if gotFrame == nil || gotStatus.State != Paused {
		t.Fatalf("worker did not settle paused with initial frame: frame=%v status=%+v", gotFrame, gotStatus)
	}
	if !gotStatus.CaptionCuesAvailable || gotStatus.cueData == nil || gotStatus.cueData.timeline == nil || len(gotStatus.cueData.timeline.cues) != 1 || gotStatus.cueData.timeline.cues[0].Text != "sandboxed subtitle" {
		t.Fatalf("expected sidecar cue timeline to be available: %+v", gotStatus)
	}

	p := NewPlayer(PlayerOptions{
		CaptionEvents:     true,
		SuppressSubtitles: true,
		Worker:            &wcfg,
	})
	defer p.Close()
	if err := p.LoadSource(Source{
		URL:      source,
		Captions: []Caption{{Source: srtPath, Data: []byte("1\n00:00:00,000 --> 00:00:01,000\nboth\n")}},
	}); err == nil {
		t.Fatal("expected error when both Source and Data are set")
	}
	if err := p.LoadSource(Source{
		URL:      source,
		Captions: []Caption{{Data: []byte("1\n00:00:00,000 --> 00:00:02,000\ninline worker cue\n"), Default: true}},
	}); err != nil {
		t.Fatalf("Player.LoadSource inline worker caption failed: %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	var playerTL *CueTimeline
	for time.Now().Before(deadline) {
		if _, err := p.Frame(160, 90); err != nil {
			t.Fatalf("Player.Frame failed: %v", err)
		}
		playerTL, _ = p.CueTimeline()
		if playerTL != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if playerTL == nil || playerTL.Len() != 1 || playerTL.Cues()[0].Text != "inline worker cue" {
		t.Fatalf("expected inline worker cue timeline via Player, got %v", playerTL)
	}

	// Invalid cue timing in inline bytes must never be parsed in the host or abort
	// video playback; the confined helper rejects it and surfaces CaptionCueErr on Status.
	if err := p.LoadSource(Source{
		URL:      source,
		Captions: []Caption{{Data: []byte("1\n00:00:02,000 --> 00:00:01,000\nbad timing\n"), Format: CueSRT, Default: true}},
	}); err != nil {
		t.Fatalf("invalid inline caption must not abort LoadSource: %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	var corruptCueErr error
	for time.Now().Before(deadline) {
		s, err := p.Status()
		if err != nil {
			t.Fatalf("Status failed on invalid inline caption: %v", err)
		}
		if s.CaptionCueErr != nil {
			corruptCueErr = s.CaptionCueErr
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if corruptCueErr == nil {
		t.Fatal("expected CaptionCueErr from confined worker on invalid inline SRT")
	}

	// Standalone confined cue parsing runs in ServeWorker without a video or libmpv.
	confinedTL, err := ParseCueTimelineConfined(
		context.Background(),
		strings.NewReader("1\n00:00:00,250 --> 00:00:01,500\n<b>Never</b> gonna give you up\n"),
		CueAuto,
		wcfg,
	)
	if err != nil {
		t.Fatalf("ParseCueTimelineConfined failed: %v", err)
	}
	if confinedTL.Len() != 1 || confinedTL.Cues()[0].Text != "Never gonna give you up" {
		t.Fatalf("unexpected confined timeline: %+v", confinedTL.Cues())
	}
	if _, err := ParseCuesConfined(context.Background(), strings.NewReader("not an srt"), CueAuto, wcfg); err == nil {
		t.Fatal("expected ParseCuesConfined to reject malformed SRT")
	}
	if _, err := ParseCuesConfined(context.Background(), bytes.NewReader([]byte{0xff, 0xfe, 0xfd}), CueAuto, wcfg); err == nil {
		t.Fatal("expected ParseCuesConfined to reject invalid UTF-8 bytes")
	}
}

func TestWorkerConnDiagnosticsPreserveEOF(t *testing.T) {
	for _, detail := range []string{"", "  startup denied\n"} {
		a, b := net.Pipe()
		c := &workerConn{ReadWriteCloser: a, stderr: func() string { return detail }}
		_ = b.Close()
		_, err := c.Read(make([]byte, 1))
		_ = c.Close()
		if !errors.Is(err, io.EOF) {
			t.Fatalf("lost EOF: %v", err)
		}
		if detail == "" && err != io.EOF {
			t.Fatalf("empty diagnostics changed error: %v", err)
		}
		if detail != "" && !strings.HasSuffix(err.Error(), "worker stderr: startup denied") {
			t.Fatalf("missing trimmed diagnostics: %v", err)
		}
	}

	// Verify wait drains late stderr when the socket closes before os/exec finishes copying stderr.
	a, b := net.Pipe()
	drained := false
	c := &workerConn{
		ReadWriteCloser: a,
		stderr: func() string {
			if drained {
				return "sandbox denied open\n"
			}
			return ""
		},
		wait: func(context.Context) (*os.ProcessState, error) {
			drained = true
			return nil, nil
		},
	}
	_ = b.Close()
	_, err := c.Read(make([]byte, 1))
	_ = c.Close()
	if !errors.Is(err, io.EOF) || !strings.HasSuffix(err.Error(), "worker stderr: sandbox denied open") {
		t.Fatalf("wait did not drain late stderr: %v", err)
	}
}

func TestWorkerPolicySystemConfig(t *testing.T) {
	const config = "/private/etc/ssl/openssl.cnf"
	base := ntmediabox.DefaultPolicy("/worker", "/media", "/video.mp4", "")
	got := workerPolicy("/worker", "/media", "/video.mp4", "")
	if runtime.GOOS == "darwin" {
		if st, err := os.Stat(config); err == nil && st.Mode().IsRegular() {
			base.ReadPaths = append(base.ReadPaths, config)
		}
	}
	if !slices.Equal(got.ReadPaths, base.ReadPaths) || len(got.WritePaths) != 0 || got.AllowUnsandboxed {
		t.Fatalf("unexpected worker permissions: %+v", got)
	}
}
