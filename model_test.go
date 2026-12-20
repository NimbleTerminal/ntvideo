package ntvideo

import (
	"errors"
	"image"
	"image/color"
	"nimbleterminal.dev/ntpicture"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

type fakeBackend struct {
	ops    []string
	seeks  []time.Duration
	fit    FitMode
	bounds CellRect
	closed int
	status Status
	img    image.Image
	err    error
}

func (b *fakeBackend) Load(Source) error { b.ops = append(b.ops, "load"); return nil }
func (b *fakeBackend) Play() error       { b.ops = append(b.ops, "play"); return nil }
func (b *fakeBackend) Pause() error      { b.ops = append(b.ops, "pause"); return nil }
func (b *fakeBackend) Seek(t time.Duration) error {
	b.ops = append(b.ops, "seek")
	b.seeks = append(b.seeks, t)
	return nil
}
func (b *fakeBackend) SetFit(f FitMode) error              { b.fit = f; return nil }
func (b *fakeBackend) SetVolume(float64) error             { return nil }
func (b *fakeBackend) SetMuted(bool) error                 { return nil }
func (b *fakeBackend) SelectTrack(string, string) error    { return nil }
func (b *fakeBackend) Layout(CellRect, bool) error         { return nil }
func (b *fakeBackend) Poll() (Status, error)               { return b.status, b.err }
func (b *fakeBackend) Frame(int, int) (image.Image, error) { return b.img, nil }
func (b *fakeBackend) Close() error                        { b.closed++; return nil }
func fakeModel() (*Model, *fakeBackend) {
	m := New(WithSource("clip.mp4"))
	b := &fakeBackend{status: Status{State: Paused}}
	m.engine.b = b
	return m, b
}

// messages runs a command and flattens any batch into the messages it yields.
func messages(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, messages(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}
func TestCommandOrderAndClose(t *testing.T) {
	m, b := fakeModel()
	m.Play()
	m.Pause()
	m.Seek(time.Second)
	msg := m.sample()().(sampleMsg)
	m.Update(msg)
	if !reflect.DeepEqual(b.ops, []string{"load", "play", "pause", "seek"}) {
		t.Fatal(b.ops)
	}
	m.Close()
	m.Close()
	m.Play()
	if b.closed != 1 {
		t.Fatal(b.closed)
	}
	if cmd := m.Update(wakeMsg{m.id}); cmd != nil {
		t.Fatal("closed model scheduled work")
	}
	if s, _ := m.engine.sample(10, 10); !errors.Is(s.Err, ErrClosed) {
		t.Fatal(s)
	}
}
func TestIsolationAndStaleFrames(t *testing.T) {
	m, _ := fakeModel()
	other, _ := fakeModel()
	m.busy = true
	if m.Update(sampleMsg{id: other.id, status: Status{State: Playing}}) != nil || m.status.State == Playing {
		t.Fatal("cross-widget message")
	}
	epoch := m.epoch
	m.SetBounds(CellRect{Cols: 5, Rows: 3})
	m.Update(sampleMsg{id: m.id, epoch: epoch, frame: image.NewRGBA(image.Rect(0, 0, 1, 1))})
	if m.busy {
		t.Fatal("stale frame stalled scheduling")
	}
	if got := m.View(); len(strings.Split(got, "\n")) != 3 {
		t.Fatalf("bad rows %q", got)
	}
}
func TestBoundsAndVisibility(t *testing.T) {
	m, _ := fakeModel()
	m.SetBounds(CellRect{X: 3, Y: 4, Cols: 7, Rows: 2})
	m.SetVisible(false)
	if got := m.View(); got != "       \n       " {
		t.Fatalf("placeholder %q", got)
	}
	if m.Bounds().X != 3 {
		t.Fatal("lost origin")
	}
	m.SetSize(-1, 0)
	if m.View() != "" {
		t.Fatal("zero-sized view must be empty")
	}
}
func TestOneSampleInFlight(t *testing.T) {
	m, _ := fakeModel()
	cmd := m.sample()
	if m.sample() != nil {
		t.Fatal("concurrent sample")
	}
	msg := cmd()
	next := m.Update(msg)
	if next == nil || m.busy {
		t.Fatal("cycle did not finish")
	}
}
func TestSourceAndStatusOwnership(t *testing.T) {
	captions := []Caption{{Label: "original"}}
	m := New(WithMedia(Source{Captions: captions}))
	captions[0].Label = "changed"
	if m.cfg.source.Captions[0].Label != "original" {
		t.Fatal("source aliases caller")
	}
	m.status.AudioTracks = []Track{{ID: "1"}}
	s := m.Status()
	s.AudioTracks[0].ID = "2"
	if m.Status().AudioTracks[0].ID != "1" {
		t.Fatal("status aliases model")
	}
}

func TestStaleSampleDoesNotReplaceStatus(t *testing.T) {
	for name, change := range map[string]func(*Model){
		"seek":     func(m *Model) { m.Seek(time.Second) },
		"load":     func(m *Model) { m.Load(Source{URL: "new.mp4"}) },
		"captions": func(m *Model) { m.SelectCaptionTrack("2") },
	} {
		t.Run(name, func(t *testing.T) {
			m, b := fakeModel()
			defer m.Close()
			m.Update(m.sample()())
			b.status = Status{State: Playing, CurrentTime: 8 * time.Second, Duration: time.Minute,
				AudioTracks: []Track{{ID: "old"}}, CaptionTracks: []Track{{ID: "old"}}, CaptionText: "old"}
			stale := m.sample()()
			change(m)
			want := m.Status()
			for _, msg := range messages(m.Update(stale)) {
				if event, ok := msg.(EventMsg); ok {
					t.Fatalf("stale status event: %+v", event)
				}
			}
			if !reflect.DeepEqual(m.Status(), want) {
				t.Fatalf("stale status replaced current: got %+v, want %+v", m.Status(), want)
			}
			b.status = Status{State: Paused, CurrentTime: time.Second}
			fresh := m.sample()
			if fresh == nil {
				t.Fatal("stale sample stalled producer")
			}
			m.Update(fresh())
			if m.Status().CurrentTime != time.Second {
				t.Fatal("fresh status was discarded")
			}
		})
	}
}

func TestStatusEventOwnsTrackSlices(t *testing.T) {
	m, b := fakeModel()
	defer m.Close()
	b.status.AudioTracks = []Track{{ID: "audio"}}
	b.status.CaptionTracks = []Track{{ID: "caption"}}
	found := false
	for _, msg := range messages(m.Update(m.sample()())) {
		if event, ok := msg.(EventMsg); ok {
			found = true
			event.Status.AudioTracks[0].ID = "edited"
			event.Status.CaptionTracks[0].ID = "edited"
		}
	}
	if !found || m.Status().AudioTracks[0].ID != "audio" || m.Status().CaptionTracks[0].ID != "caption" {
		t.Fatal("event aliases model tracks")
	}
}
func TestInitIsIdempotent(t *testing.T) {
	m, _ := fakeModel()
	if m.Init() == nil {
		t.Fatal("missing init")
	}
	if m.Init() != nil {
		t.Fatal("second init")
	}
	m.Close()
}

func TestEmptySourceSkipsLoad(t *testing.T) {
	m := New(WithWidth(4), WithHeight(2))
	b := &fakeBackend{status: Status{State: Idle}}
	m.engine.b = b
	m.Update(m.sample()())
	if len(b.ops) != 0 || m.status.State != Idle || m.status.Err != nil {
		t.Fatalf("poster-only widget touched the backend: ops=%v status=%+v", b.ops, m.status)
	}
	m.Load(Source{URL: "clip.mp4"})
	m.Update(m.sample()())
	if !reflect.DeepEqual(b.ops, []string{"load"}) {
		t.Fatal(b.ops)
	}
}
func TestEventOnlyWhenStatusChanges(t *testing.T) {
	m, b := fakeModel()
	m.Update(m.sample()()) // first sample: load applied, state Paused
	count := func(cmd tea.Cmd) int {
		n := 0
		for _, msg := range messages(cmd) {
			if _, ok := msg.(EventMsg); ok {
				n++
			}
		}
		return n
	}
	if n := count(m.Update(m.sample()())); n != 0 {
		t.Fatalf("unchanged status emitted %d events", n)
	}
	b.status.CurrentTime = time.Second
	if n := count(m.Update(m.sample()())); n != 1 {
		t.Fatalf("changed status emitted %d events", n)
	}
	b.status.AudioTracks = []Track{{ID: "1"}}
	if n := count(m.Update(m.sample()())); n != 1 {
		t.Fatalf("track change emitted %d events", n)
	}
	b.err = errors.New("boom")
	if n := count(m.Update(m.sample()())); n != 1 {
		t.Fatalf("error emitted %d events", n)
	}
}

func TestErrorsPersistUntilNextOperation(t *testing.T) {
	m, b := fakeModel()
	b.err = errors.New("media failed")
	s, _ := m.engine.sample(1, 1)
	if s.Err == nil {
		t.Fatal("missing error")
	}
	b.err = nil
	s, _ = m.engine.sample(1, 1)
	if s.Err == nil || s.State != Failed {
		t.Fatal("error disappeared before application could handle it")
	}
	m.Play()
	s, _ = m.engine.sample(1, 1)
	if s.Err != nil {
		t.Fatal(s.Err)
	}
}

type blockingBackend struct {
	fakeBackend
	entered, release chan struct{}
}

func (b *blockingBackend) Poll() (Status, error) { close(b.entered); <-b.release; return Status{}, nil }
func TestEnqueueDoesNotWaitForBackend(t *testing.T) {
	m := New()
	b := &blockingBackend{entered: make(chan struct{}), release: make(chan struct{})}
	m.engine.b = b
	done := make(chan struct{})
	go func() { m.engine.sample(0, 0); close(done) }()
	<-b.entered
	queued := make(chan struct{})
	go func() { m.Play(); close(queued) }()
	select {
	case <-queued:
	case <-time.After(time.Second):
		close(b.release)
		t.Fatal("input blocked behind backend")
	}
	close(b.release)
	<-done
	m.Close()
}

func TestKittyMediumDefaultsToSharedMemory(t *testing.T) {
	m := New()
	if got := m.cfg.kittyMedium; got != ntpicture.KittyMediumSharedMemory {
		t.Fatalf("default medium = %v, want shared memory", got)
	}
	m = New(WithKittyMedium(ntpicture.KittyMediumDirect))
	if got := m.cfg.kittyMedium; got != ntpicture.KittyMediumDirect {
		t.Fatalf("medium = %v, want direct", got)
	}
}

func TestTransportReportsPresentedMedium(t *testing.T) {
	m := New()
	if m.dom {
		t.Skip("browser host presents through the DOM")
	}
	if got := m.Transport(); got != "glyph" {
		t.Fatalf("transport before Kitty = %q, want glyph", got)
	}
	m.transport = "kitty/shm"
	if got := m.Transport(); got != "glyph" {
		t.Fatalf("transport stays glyph until Kitty is selected, got %q", got)
	}
	for _, tc := range []struct {
		frame ntpicture.Status
		want  string
	}{
		{ntpicture.Status{Medium: ntpicture.KittyMediumSharedMemory, Format: ntpicture.KittyFormatRGBA}, "kitty/shm"},
		{ntpicture.Status{Medium: ntpicture.KittyMediumDirect, Format: ntpicture.KittyFormatRGBA}, "kitty/rgba"},
		{ntpicture.Status{Medium: ntpicture.KittyMediumDirect, Format: ntpicture.KittyFormatPNG}, "kitty/png"},
	} {
		if got := kittyTransport(tc.frame); got != tc.want {
			t.Fatalf("kittyTransport(%+v) = %q, want %q", tc.frame, got, tc.want)
		}
	}
}

// glyphModel is a model whose picture is drawn as glyphs, so View shows the
// pixels of the picture.
func glyphModel(poster image.Image) (*Model, *fakeBackend) {
	m := New(WithSource("clip.mp4"), WithPoster(poster), WithRenderMode(RenderGlyph), WithWidth(8), WithHeight(4))
	b := &fakeBackend{status: Status{State: Paused}}
	m.engine.b = b
	return m, b
}

func TestSetPosterBeforeFrames(t *testing.T) {
	red, blue := solidFrame(color.RGBA{R: 255, A: 255}), solidFrame(color.RGBA{B: 255, A: 255})
	m, _ := glyphModel(red)
	defer m.Close()
	drivePicture(t, m, m.Init())
	before := m.View()
	drivePicture(t, m, m.SetPoster(blue))
	want, _ := glyphModel(blue)
	defer want.Close()
	drivePicture(t, want, want.Init())
	if got := m.View(); got != want.View() || got == before {
		t.Fatalf("poster not replaced:\n got %q\nwant %q\nold  %q", got, want.View(), before)
	}
	if m.Ready() {
		t.Fatal("a poster must not mark Ready()")
	}
}

func TestSetPosterBeforeInit(t *testing.T) {
	red, blue := solidFrame(color.RGBA{R: 255, A: 255}), solidFrame(color.RGBA{B: 255, A: 255})
	m, _ := glyphModel(red)
	defer m.Close()
	drivePicture(t, m, m.SetPoster(blue))
	drivePicture(t, m, m.Init())
	want, _ := glyphModel(blue)
	defer want.Close()
	drivePicture(t, want, want.Init())
	if m.View() != want.View() {
		t.Fatal("Init did not show the poster set before it")
	}
}

func TestSetPosterAfterFrame(t *testing.T) {
	red, blue := solidFrame(color.RGBA{R: 255, A: 255}), solidFrame(color.RGBA{B: 255, A: 255})
	m, b := glyphModel(red)
	defer m.Close()
	drivePicture(t, m, m.Init())
	b.img = solidFrame(color.White)
	drivePicture(t, m, m.Update(m.sample()()))
	if !m.Ready() {
		t.Fatal("expected Ready() after the first frame")
	}
	shown := m.View()
	if cmd := m.SetPoster(blue); cmd != nil {
		drivePicture(t, m, cmd)
	}
	if m.View() != shown {
		t.Fatal("SetPoster replaced a frame that was playing")
	}
	if m.cfg.poster != blue {
		t.Fatal("the poster was not recorded for a later source")
	}
}

func TestSetPosterDuringFirstFrame(t *testing.T) {
	poster := solidFrame(color.Black)
	m, b := glyphModel(poster)
	defer m.Close()
	drivePicture(t, m, m.Init())
	before := m.View()
	b.img = solidFrame(color.White)
	frame := m.Update(m.sample()())
	if m.Ready() || !m.awaiting {
		t.Fatal("expected the first video frame to be pending")
	}
	late := m.SetPoster(poster)
	drivePicture(t, m, frame)
	drivePicture(t, m, late)
	if !m.Ready() || m.View() == before || m.awaiting {
		t.Fatal("late poster displaced the first frame or stalled playback")
	}

	m.Load(Source{URL: "song.mp3"})
	drivePicture(t, m, m.SetPoster(poster))
	if m.Ready() || m.View() != before {
		t.Fatal("new source should accept a poster without becoming ready")
	}
}

// posterView is what a widget showing poster, and nothing else, draws.
func posterView(t *testing.T, poster image.Image) string {
	t.Helper()
	m, _ := glyphModel(poster)
	defer m.Close()
	drivePicture(t, m, m.Init())
	return m.View()
}

// A host that restores a saved position seeks in the same update as Init. An
// audio source never presents a frame, so the seek must not cancel the poster.
func TestSeekBeforePosterPresented(t *testing.T) {
	red := solidFrame(color.RGBA{R: 255, A: 255})
	m, b := glyphModel(red)
	defer m.Close()
	init := m.Init()
	m.Seek(time.Minute)
	drivePicture(t, m, init)
	drivePicture(t, m, m.Update(m.sample()()))
	if !reflect.DeepEqual(b.seeks, []time.Duration{time.Minute}) {
		t.Fatalf("seeks = %v", b.seeks)
	}
	if got, want := m.View(), posterView(t, red); got != want {
		t.Fatalf("seek cancelled the poster:\n got %q\nwant %q", got, want)
	}
}

// Loading audio after video shows the poster again, or nothing, but never the
// previous source's last frame.
func TestLoadAudioAfterVideoDropsLastFrame(t *testing.T) {
	for _, poster := range []image.Image{solidFrame(color.RGBA{R: 255, A: 255}), nil} {
		m, b := glyphModel(poster)
		want := posterView(t, poster)
		drivePicture(t, m, m.Init())
		b.img = solidFrame(color.White)
		drivePicture(t, m, m.Update(m.sample()()))
		if !m.Ready() || m.View() == want {
			t.Fatal("expected the video frame on screen")
		}
		b.img = nil
		m.Load(Source{URL: "song.flac"})
		drivePicture(t, m, m.Update(m.sample()()))
		if got := m.View(); got != want {
			t.Fatalf("poster %v: the previous video's frame outlived it:\n got %q\nwant %q", poster != nil, got, want)
		}
		if m.Ready() {
			t.Fatal("audio must not mark Ready()")
		}
		m.Close()
	}
}

// stuckBackend blocks its first Poll, as a libmpv whose core thread is busy
// blocks every call: for hold if it is set, else until release is closed.
type stuckBackend struct {
	fakeBackend
	once     sync.Once
	entered  chan struct{}
	release  chan struct{}
	hold     time.Duration
	closeErr error
	closes   atomic.Int32
	closed   chan struct{} // closed by the first Close
}

func newStuckBackend() *stuckBackend {
	return &stuckBackend{fakeBackend: fakeBackend{status: Status{State: Paused}}, entered: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{})}
}
func (b *stuckBackend) Poll() (Status, error) {
	first := false
	b.once.Do(func() { first = true; close(b.entered) })
	if first {
		if b.hold > 0 {
			time.Sleep(b.hold)
		} else {
			<-b.release
		}
	}
	return b.status, nil
}
func (b *stuckBackend) Close() error {
	if b.closes.Add(1) == 1 {
		close(b.closed)
	}
	return b.closeErr
}

// sampling starts a sample on m in the background and returns once it is
// inside the backend's Poll.
func sampling(m *Model, b *stuckBackend) {
	m.engine.b = b
	go m.sample()()
	<-b.entered
}

// Closing during a healthy sample waits for it, so the backend is closed and
// its error reported when Release returns.
func TestReleaseWaitsForHealthySample(t *testing.T) {
	m, _ := fakeModel()
	b := newStuckBackend()
	b.hold = 20 * time.Millisecond
	b.closeErr = errors.New("close failed")
	sampling(m, b)
	if err := m.Release(); !errors.Is(err, b.closeErr) {
		t.Fatalf("Release = %v, want the backend's close error", err)
	}
	if n := b.closes.Load(); n != 1 {
		t.Fatalf("backend closed %d times before Release returned", n)
	}
}

func TestCloseWaitsForHealthySample(t *testing.T) {
	m, _ := fakeModel()
	b := newStuckBackend()
	b.hold = 20 * time.Millisecond
	sampling(m, b)
	m.Close()
	if n := b.closes.Load(); n != 1 {
		t.Fatalf("backend closed %d times before Close returned", n)
	}
}

// Close runs on the host's event loop: a stuck backend may delay it by the
// grace, but must not freeze it.
func TestReleaseDoesNotWaitForStuckBackend(t *testing.T) {
	defer func(d time.Duration) { closeGrace = d }(closeGrace)
	closeGrace = 50 * time.Millisecond
	m, _ := fakeModel()
	b := newStuckBackend()
	b.closeErr = errors.New("close failed")
	sampling(m, b)
	start := time.Now()
	if err := m.Release(); err != nil {
		t.Fatalf("Release = %v, want nil while the backend is stuck", err)
	}
	if took := time.Since(start); took < closeGrace || took > closeGrace+time.Second {
		t.Fatalf("Release took %v with a %v grace", took, closeGrace)
	}
	if n := b.closes.Load(); n != 0 {
		t.Fatal("backend closed while its call was still running")
	}
	close(b.release)
	select {
	case <-b.closed:
	case <-time.After(time.Second):
		t.Fatal("backend not closed after its call returned")
	}
	time.Sleep(20 * time.Millisecond)
	if n := b.closes.Load(); n != 1 {
		t.Fatalf("backend closed %d times", n)
	}
	if err := m.Release(); err != nil {
		t.Fatal(err)
	}
}

// With no call in flight, close takes the lock at once: it closes the backend
// and reports its error, and closing again does nothing.
func TestEngineCloseIdle(t *testing.T) {
	if err := (&engine{}).close(); err != nil {
		t.Fatalf("close with no backend = %v", err)
	}
	b := newStuckBackend()
	b.closeErr = errors.New("close failed")
	e := &engine{b: b}
	if err := e.close(); !errors.Is(err, b.closeErr) {
		t.Fatalf("close = %v, want the backend's close error", err)
	}
	if err := e.close(); err != nil {
		t.Fatalf("second close = %v", err)
	}
	if n := b.closes.Load(); n != 1 {
		t.Fatalf("backend closed %d times", n)
	}
}

func TestStalledSampleReportsAndRecovers(t *testing.T) {
	defer func(d time.Duration) { sampleStallTimeout = d }(sampleStallTimeout)
	sampleStallTimeout = 20 * time.Millisecond
	m, _ := fakeModel()
	defer m.Close()
	b := newStuckBackend()
	m.engine.b = b
	stall, ok := m.sample()().(stallMsg)
	if !ok {
		t.Fatal("expected a stall report")
	}
	cmd := m.Update(stall)
	if s := m.Status(); s.State != Failed || !errors.Is(s.Err, ErrBackendStalled) {
		t.Fatalf("status during the stall: %+v", s)
	}
	if m.sample() != nil {
		t.Fatal("a new sample started behind the stuck one")
	}
	close(b.release)
	var late *sampleMsg
	reported := false
	for _, msg := range messages(cmd) {
		switch msg := msg.(type) {
		case EventMsg:
			reported = reported || errors.Is(msg.Status.Err, ErrBackendStalled)
		case sampleMsg:
			late = &msg
		}
	}
	if !reported || late == nil {
		t.Fatalf("stall event %v, late sample %v", reported, late != nil)
	}
	m.Update(*late)
	if s := m.Status(); s.State != Paused || s.Err != nil {
		t.Fatalf("did not recover: %+v", s)
	}
}

func TestWithAudioOutput(t *testing.T) {
	if New().cfg.noAudioOutput || New(WithAudioOutput(true)).cfg.noAudioOutput || !New(WithAudioOutput(false)).cfg.noAudioOutput {
		t.Fatal("WithAudioOutput not recorded")
	}
}
