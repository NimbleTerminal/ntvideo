//go:build (darwin || linux || windows) && (amd64 || arm64)

package ntvideo

import (
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

type mpvBackend struct {
	handle           unsafe.Pointer
	lib              *mpvLibrary
	cfg              config
	stop, done       chan struct{}
	wakeRender       chan struct{}
	fastAsk          atomic.Bool // A live stream plays: renderer asks every liveAskInterval.
	mu               sync.Mutex  // Protects only frame exchange; renderer never waits on control APIs.
	width, height    int
	latest           image.Image
	renderErr        error
	controlErr       error // ABI errors from metadata reads, consumed by Poll.
	redraw           bool
	loading, loaded  bool
	seekPending      bool
	deferredSeek     *time.Duration // Latest seek requested while the file is loading.
	aspect           float64        // Control-thread metadata; dimensions sent to renderer under mu.
	video            bool           // The loaded source has a decoded video stream; control thread only.
	captions         []Caption
	tracksAt         time.Time
	audio, subtitles []Track
	cueFiles         map[string]nativeCueFile
	captionFiles     map[string]string
	inlineDir        string
	cueSeekSerial    uint64
}

// mpvDebugOptions are appended to every player's options. Only tests set them,
// from NTVIDEO_TEST_MPV_LOG and NTVIDEO_TEST_MPV_AO.
var mpvDebugOptions [][2]string

func platformCapabilities() CapabilitySet {
	return CapabilitySet{Playback: true, Audio: true, Captions: true, AudioTrackSelection: true}
}
func newBackend(c config) (backend, error) {
	lib, err := openMPV(c.libraryPath)
	if err != nil {
		return nil, err
	}
	var handle unsafe.Pointer
	if err := lib.fn("mpv_create").call(unsafe.Pointer(&handle)); err != nil {
		lib.close()
		return nil, err
	}
	b := &mpvBackend{lib: lib, handle: handle, cfg: c, stop: make(chan struct{}), done: make(chan struct{}), wakeRender: make(chan struct{}, 1), width: 480, height: 320}
	if b.handle == nil {
		lib.close()
		return nil, errors.New("ntvideo: could not allocate media backend")
	}
	// Sources are opened by libmpv alone: no user config, no Lua scripts, and no
	// youtube-dl hook, which would otherwise run an external program for URLs.
	// Without an audio device, play silently instead of failing.
	opts := [][2]string{{"config", "no"}, {"input-default-bindings", "no"}, {"input-vo-keyboard", "no"}, {"osc", "no"}, {"access-references", "no"}, {"demuxer-lavf-o", "protocol_whitelist=file"}, {"stream-lavf-o", "protocol_whitelist=file"}, {"sub-auto", "no"}, {"audio-file-auto", "no"}, {"terminal", "no"}, {"load-scripts", "no"}, {"ytdl", "no"}, {"vo", "libmpv"}, {"hwdec", "auto-copy"}, {"keep-open", "yes"}, {"idle", "yes"}, {"pause", "yes"}, {"audio-display", "no"}, {"osd-level", "0"}, {"audio-fallback-to-null", "yes"}}
	if c.nativeCaptionOverlay {
		opts = append(opts, [2]string{"sub-visibility", "no"})
	}
	if c.stream != nil {
		opts = append(opts, streamOptionsFor(c.live)...)
	}
	opts = append(opts, mpvDebugOptions...)
	if c.disableHW {
		opts = append(opts, [2]string{"hwdec", "no"})
	}
	if c.disableAudio {
		opts = append(opts, [2]string{"ao", "null"}, [2]string{"aid", "no"})
	} else if c.noAudioOutput {
		opts = append(opts, [2]string{"ao", "null"})
	}
	for _, o := range opts {
		if err := b.option(o[0], o[1]); err != nil {
			b.destroy()
			return nil, err
		}
	}
	if err := b.lib.err(b.lib.fn("mpv_initialize").integer(unsafe.Pointer(&b.handle))); err != nil {
		b.destroy()
		return nil, err
	}
	ready := make(chan error, 1)
	go b.renderLoop(ready)
	if err := <-ready; err != nil {
		b.destroy()
		return nil, err
	}
	if err := b.SetVolume(c.volume); err != nil {
		b.Close()
		return nil, err
	}
	if err := b.SetMuted(c.muted); err != nil {
		b.Close()
		return nil, err
	}
	if c.loop {
		if err := b.property("loop-file", "inf"); err != nil {
			b.Close()
			return nil, err
		}
	}
	return b, nil
}
func (b *mpvBackend) destroy() error {
	err := b.lib.fn("mpv_terminate_destroy").call(nil, unsafe.Pointer(&b.handle))
	b.lib.close()
	return err
}
func (b *mpvBackend) set(fn, name, value string) error {
	n, v := cstring(name), cstring(value)
	return b.lib.err(b.lib.fn(fn).integer(unsafe.Pointer(&b.handle), unsafe.Pointer(&n), unsafe.Pointer(&v)))
}
func (b *mpvBackend) option(name, value string) error {
	return b.set("mpv_set_option_string", name, value)
}
func (b *mpvBackend) property(name, value string) error {
	return b.set("mpv_set_property_string", name, value)
}
func (b *mpvBackend) command(a, arg, c string, extra ...string) error {
	values := []string{a}
	if arg != "" || c != "" || len(extra) > 0 {
		values = append(values, arg)
	}
	if c != "" || len(extra) > 0 {
		values = append(values, c)
	}
	values = append(values, extra...)
	args := make([]*byte, len(values)+1)
	for i, value := range values {
		if strings.ContainsRune(value, 0) {
			return errors.New("ntvideo: invalid source or track")
		}
		args[i] = cstring(value)
	}
	ptr := unsafe.Pointer(&args[0])
	code, err := b.lib.fn("mpv_command").integer(unsafe.Pointer(&b.handle), unsafe.Pointer(&ptr))
	runtime.KeepAlive(args)
	return b.lib.err(code, err)
}
func (b *mpvBackend) number(name string) float64 {
	n := cstring(name)
	format := int32(5)
	var value float64
	ptr := unsafe.Pointer(&value)
	_, err := b.lib.fn("mpv_get_property").integer(unsafe.Pointer(&b.handle), unsafe.Pointer(&n), unsafe.Pointer(&format), unsafe.Pointer(&ptr))
	b.recordControlError(err)
	return value
}

// streamClock returns time-pos, and what libmpv subtracts from the stream's own
// times to get it. That can be negative. ok is false until both are known, which
// number cannot tell from 0.
func (b *mpvBackend) streamClock() (pos, start time.Duration, ok bool) {
	var values [2]float64
	for i, name := range []string{"time-pos", "demuxer-start-time"} {
		n, format, value := cstring(name), int32(5), unsafe.Pointer(&values[i])
		code, err := b.lib.fn("mpv_get_property").integer(unsafe.Pointer(&b.handle), unsafe.Pointer(&n), unsafe.Pointer(&format), unsafe.Pointer(&value))
		b.recordControlError(err)
		if err != nil || code < 0 || math.IsNaN(values[i]) || math.Abs(values[i]) > 1e9 {
			return 0, 0, false
		}
	}
	return time.Duration(values[0] * float64(time.Second)), time.Duration(values[1] * float64(time.Second)), true
}
func (b *mpvBackend) flag(name string) bool {
	n := cstring(name)
	format := int32(3)
	var value int32
	ptr := unsafe.Pointer(&value)
	_, err := b.lib.fn("mpv_get_property").integer(unsafe.Pointer(&b.handle), unsafe.Pointer(&n), unsafe.Pointer(&format), unsafe.Pointer(&ptr))
	b.recordControlError(err)
	return value != 0
}
func (b *mpvBackend) text(name string) string {
	n := cstring(name)
	var value unsafe.Pointer
	if err := b.lib.fn("mpv_get_property_string").call(unsafe.Pointer(&value), unsafe.Pointer(&b.handle), unsafe.Pointer(&n)); err != nil {
		b.recordControlError(err)
		return ""
	}
	if value == nil {
		return ""
	}
	defer func() { b.recordControlError(b.lib.fn("mpv_free").call(nil, unsafe.Pointer(&value))) }()
	return goString(value)
}
func (b *mpvBackend) recordControlError(err error) {
	if b.controlErr == nil {
		b.controlErr = err
	}
}
func (b *mpvBackend) cleanupInlineDir() {
	if b.inlineDir != "" {
		_ = os.RemoveAll(b.inlineDir)
		b.inlineDir = ""
	}
}
func (b *mpvBackend) notifyRender() {
	select {
	case b.wakeRender <- struct{}{}:
	default:
	}
}
func (b *mpvBackend) Load(s Source) error {
	s = cloneSource(s)
	if b.cfg.stream != nil {
		s.URL = streamURL(b.cfg.stream)
	} else {
		path, err := validateLocalFile(s.URL, b.cfg.limits)
		if err != nil {
			return err
		}
		s.URL = path
	}
	normLimits := b.cfg.limits.normalized()
	inlineExts := make([]string, len(s.Captions))
	hasInline := false
	for i, cap := range s.Captions {
		if cap.Data != nil {
			ext, err := stageInlineCaptionExt(cap, normLimits.MaxFileBytes)
			if err != nil {
				return err
			}
			inlineExts[i] = ext
			hasInline = true
			continue
		}
		cpath, err := validateLocalFile(cap.Source, b.cfg.limits)
		if err != nil {
			return err
		}
		s.Captions[i].Source = cpath
	}
	b.cleanupInlineDir()
	if hasInline {
		rawDir, err := os.MkdirTemp("", "ntvideo-inline-")
		if err != nil {
			return err
		}
		dir, err := filepath.EvalSymlinks(rawDir)
		if err != nil {
			_ = os.RemoveAll(rawDir)
			return err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return err
		}
		b.inlineDir = dir
		for i, cap := range s.Captions {
			if cap.Data == nil {
				continue
			}
			staged := filepath.Join(dir, fmt.Sprintf("sub-%d%s", i, inlineExts[i]))
			if err := writeWorkerBytes(staged, cap.Data, normLimits.MaxFileBytes); err != nil {
				b.cleanupInlineDir()
				return err
			}
			s.Captions[i].Source = staged
			s.Captions[i].Data = nil
		}
	}
	files := map[string]nativeCueFile{}
	for i := range s.Captions {
		cpath := s.Captions[i].Source
		if b.cfg.captionEvents {
			// Bound aggregate parser memory as well as each sidecar.
			if len(files) >= 16 {
				files[cpath] = nativeCueFile{err: errors.New("ntvideo: cue events support at most 16 sidecars")}
				continue
			}
			files[cpath] = readCueFile(cpath)
		}
	}
	b.cueFiles = files
	b.loading = true
	b.loaded = false
	b.seekPending = false
	b.deferredSeek = nil
	b.clearFrame()
	b.aspect = 0
	b.video = false
	b.captions = s.Captions
	b.audio = nil
	b.subtitles = nil
	b.captionFiles = nil
	if err := b.command("loadfile", s.URL, "replace"); err != nil {
		b.loading = false
		return err
	}
	if b.cfg.autoplay {
		return b.Play()
	}
	return b.Pause()
}
func (b *mpvBackend) Play() error {
	if err := b.property("pause", "no"); err != nil {
		return err
	}
	b.fastAsk.Store(b.cfg.live && (b.loading || b.loaded)) // After a failure nothing would end it.
	return nil
}
func (b *mpvBackend) Pause() error {
	b.fastAsk.Store(false)
	return b.property("pause", "yes")
}
func (b *mpvBackend) step() error {
	if b.loading || !b.loaded {
		return nil
	}
	if err := b.property("pause", "yes"); err != nil {
		return err
	}
	if err := b.command("frame-step", "", ""); err != nil {
		return err
	}
	b.clearFrame()
	return nil
}
func (b *mpvBackend) Seek(t time.Duration) error {
	if b.loading {
		b.deferredSeek = &t
		return nil
	}
	if err := b.command("seek", strconv.FormatFloat(t.Seconds(), 'f', 6, 64), "absolute+exact"); err != nil {
		return err
	}
	b.seekPending = true
	b.clearFrame()
	return nil
}
func (b *mpvBackend) SetVolume(v float64) error {
	return b.property("volume", strconv.FormatFloat(v*100, 'f', 3, 64))
}
func (b *mpvBackend) SetMuted(v bool) error {
	s := "no"
	if v {
		s = "yes"
	}
	return b.property("mute", s)
}
func (b *mpvBackend) SelectTrack(kind, id string) error {
	name := "sid"
	if kind == "audio" {
		name = "aid"
	}
	if id == "" {
		id = "no"
	} else if _, err := strconv.Atoi(id); err != nil {
		return errors.New("ntvideo: unknown track")
	}
	b.tracksAt = time.Time{}
	return b.property(name, id)
}
func (b *mpvBackend) setCaptionOverlay(enabled bool) error {
	visibility := "yes"
	if enabled {
		visibility = "no"
	}
	if err := b.property("sub-visibility", visibility); err != nil {
		return err
	}
	b.clearFrame()
	return nil
}
func (b *mpvBackend) Layout(_ CellRect, visible bool) error {
	b.mu.Lock()
	b.redraw = true
	if !visible {
		b.width, b.height = 1, 1
		b.latest = nil
	}
	b.mu.Unlock()
	b.notifyRender()
	return nil
}
func (*mpvBackend) SetFit(FitMode) error { return nil } // picture owns native fitting.
func (b *mpvBackend) Poll() (Status, error) {
	var eventErr error
	for i := 0; i < 256; i++ {
		var event unsafe.Pointer
		timeout := float64(0)
		if err := b.lib.fn("mpv_wait_event").call(unsafe.Pointer(&event), unsafe.Pointer(&b.handle), unsafe.Pointer(&timeout)); err != nil {
			return Status{State: Failed}, err
		}
		if event == nil {
			break
		}
		ev := *(*mpvEvent)(event)
		if ev.ID == mpvEventNone {
			break
		}
		if ev.ID == mpvEventSeek && !b.cfg.loop {
			b.cueSeekSerial++
		} // Model.Seek marks explicit seeks; automatic native loops remain playback.
		code := ev.Error
		reason := int32(-1)
		if ev.ID == mpvEventEndFile && ev.Data != nil {
			end := *(*mpvEndFile)(ev.Data)
			code = end.Error
			reason = end.Reason
		}
		if e := b.lib.err(code); e != nil {
			eventErr = e
		}
		if ev.ID == mpvEventEndFile {
			b.loading = false
			b.fastAsk.Store(false)
			if reason != 0 {
				b.loaded = false // Stopped or failed; keep-open retains EOF frames.
			}
		}
		if ev.ID == mpvEventPlaybackRestart { // MPV_EVENT_PLAYBACK_RESTART: a seek/load has settled.
			b.seekPending = false
			b.clearFrame()
		}
		if ev.ID == mpvEventFileLoaded {
			b.loading = false
			b.loaded = true
			b.clearFrame()
			b.tracksAt = time.Time{}
			for _, c := range b.captions {
				mode := "auto"
				if c.Default {
					mode = "select"
				}
				if err := b.command("sub-add", c.Source, mode, c.Label, c.Language); err != nil {
					eventErr = err
				}
			}
			b.captions = nil
		}
	}
	if b.loaded {
		if err := checkDimensions(int(b.number("width")), int(b.number("height")), b.cfg.limits); err != nil {
			_ = b.command("stop", "", "")
			b.loaded = false
			b.deferredSeek = nil
			b.clearFrame()
			return Status{State: Failed}, err
		}
		// Drain load/restart events before submitting the seek, so an initial
		// playback-restart cannot mark the new seek as already settled.
		if b.deferredSeek != nil {
			target := *b.deferredSeek
			b.deferredSeek = nil
			if err := b.Seek(target); err != nil {
				eventErr = err
			}
		}
	} else if eventErr != nil {
		b.deferredSeek = nil
	}
	// Audio has no picture: the renderer would still draw black frames for it,
	// and they would replace the host's poster. Only a source with a video
	// stream (width is unset otherwise, and for a cover that is not shown)
	// presents frames.
	b.video = b.loaded && b.number("width") > 0 && b.number("height") > 0
	s := Status{State: Idle, CurrentTime: mediaDuration(b.number("time-pos")), Duration: mediaDuration(b.number("duration")), Volume: b.number("volume") / 100, Muted: b.flag("mute")}
	if b.loading {
		s.State = Loading
	}
	if b.loaded {
		s.Width = max(0, int(b.number("width")))
		s.Height = max(0, int(b.number("height")))
		if fps := b.number("container-fps"); fps > 0 && !math.IsNaN(fps) && !math.IsInf(fps, 0) {
			s.FPS = fps
		}
		s.State = Playing
		if b.flag("pause") {
			s.State = Paused
		}
		if b.flag("paused-for-cache") {
			s.State = Buffering
		}
		if b.flag("eof-reached") {
			s.State = Ended
			b.fastAsk.Store(false) // keep-open: no end-file event says so.
		}
	}
	if time.Since(b.tracksAt) > time.Second {
		b.audio = nil
		b.subtitles = nil
		b.captionFiles = make(map[string]string)
		for i, n := 0, min(128, int(b.number("track-list/count"))); i < n; i++ {
			p := fmt.Sprintf("track-list/%d/", i)
			kind := b.text(p + "type")
			t := Track{ID: b.text(p + "id"), Label: b.text(p + "title"), Language: b.text(p + "lang"), Selected: b.flag(p + "selected"), Kind: kind}
			if kind == "audio" {
				if b.flag(p + "visual-impaired") {
					t.Kind = "descriptions"
				}
				b.audio = append(b.audio, t)
			} else if kind == "sub" {
				t.Kind = "subtitles"
				b.captionFiles[t.ID] = b.text(p + "external-filename")
				b.subtitles = append(b.subtitles, t)
			}
		}
		b.tracksAt = time.Now()
	}
	// Render at the display aspect ratio rather than baking letterbox bars into
	// the frame. picture can then contain, cover, or stretch the actual video.
	dw, dh := b.number("video-out-params/dw"), b.number("video-out-params/dh")
	if dw > 0 && dh > 0 {
		b.aspect = dw / dh
	}
	s.AudioTracks = append([]Track(nil), b.audio...)
	s.CaptionTracks = append([]Track(nil), b.subtitles...)
	s.captionFiles = b.captionFiles
	b.captionSnapshot(&s)
	if b.loaded && !b.seekPending {
		s.CaptionText = captionPlainText(b.text("sub-text"))
	}
	b.mu.Lock()
	renderErr := b.renderErr
	b.renderErr = nil
	b.mu.Unlock()
	if renderErr != nil {
		eventErr = renderErr
	}
	eventErr = errors.Join(eventErr, b.controlErr)
	b.controlErr = nil
	return s, eventErr
}
func (b *mpvBackend) clearFrame() {
	b.mu.Lock()
	b.latest = nil
	b.redraw = true
	b.mu.Unlock()
	b.notifyRender()
}
func (b *mpvBackend) Frame(w, h int) (image.Image, error) {
	if !b.loaded || b.seekPending || !b.video {
		return nil, nil
	}
	if b.aspect > 0 && !math.IsInf(b.aspect, 0) && !math.IsNaN(b.aspect) {
		if float64(w)/float64(h) > b.aspect {
			w = max(1, int(math.Round(float64(h)*b.aspect)))
		} else {
			h = max(1, int(math.Round(float64(w)/b.aspect)))
		}
	}
	b.mu.Lock()
	resized := b.width != w || b.height != h
	if resized {
		b.latest = nil
	}
	b.width = w
	b.height = h
	img := b.latest
	b.latest = nil
	b.mu.Unlock()
	if resized {
		b.notifyRender()
	}
	return img, nil
}
func (b *mpvBackend) renderLoop(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(b.done)
	var renderer unsafe.Pointer
	rendererPtr := unsafe.Pointer(&renderer)
	api := cstring("sw")
	params := []mpvRenderParam{{Kind: mpvRenderParamAPIType, Data: unsafe.Pointer(api)}, {}}
	paramsPtr := unsafe.Pointer(&params[0])
	code, callErr := b.lib.fn("mpv_render_context_create").integer(unsafe.Pointer(&rendererPtr), unsafe.Pointer(&b.handle), unsafe.Pointer(&paramsPtr))
	runtime.KeepAlive(params)
	runtime.KeepAlive(api)
	if err := b.lib.err(code, callErr); err != nil {
		ready <- err
		return
	}
	defer func() { b.recordRenderError(b.lib.fn("mpv_render_context_free").call(nil, unsafe.Pointer(&renderer))) }()
	ready <- nil
	ticker := time.NewTicker(time.Second / 30)
	defer ticker.Stop()
	oldW, oldH := 0, 0
	var lastDraw time.Time
	skipped := false // The newest picture was taken from libmpv but not drawn.
	for {
		var ask <-chan time.Time // Never ready unless a live stream plays.
		if b.fastAsk.Load() {
			ask = time.After(liveAskInterval)
		}
		select {
		case <-b.stop:
			return
		case <-b.wakeRender:
		case <-ticker.C:
		case <-ask:
		}
		b.mu.Lock()
		w, h, redraw := b.width, b.height, b.redraw
		b.redraw = false
		b.mu.Unlock()
		var flags uint64
		if err := b.lib.fn("mpv_render_context_update").call(unsafe.Pointer(&flags), unsafe.Pointer(&renderer)); err != nil {
			b.recordRenderError(err)
			return
		}
		if b.cfg.live {
			draw, skip := liveDraw(flags&1 != 0, redraw || w != oldW || h != oldH, skipped, time.Since(lastDraw))
			if skip {
				taken, broken := b.skipPicture(renderer)
				if broken {
					return
				}
				skipped = skipped || taken
			}
			if !draw {
				continue
			}
			lastDraw, skipped = time.Now(), false
		} else if flags&1 == 0 && !redraw && w == oldW && h == oldH {
			continue
		}
		oldW, oldH = w, h
		data := make([]byte, w*h*4)
		size := [2]int32{int32(w), int32(h)}
		stride := uintptr(w * 4)
		format := cstring("rgb0")
		block := int32(0)
		params := []mpvRenderParam{
			{Kind: mpvRenderParamSWSize, Data: unsafe.Pointer(&size[0])},
			{Kind: mpvRenderParamSWFormat, Data: unsafe.Pointer(format)},
			{Kind: mpvRenderParamSWStride, Data: unsafe.Pointer(&stride)},
			{Kind: mpvRenderParamSWPointer, Data: unsafe.Pointer(&data[0])},
			{Kind: mpvRenderParamBlockForTargetTime, Data: unsafe.Pointer(&block)}, {},
		}
		pp := unsafe.Pointer(&params[0])
		code, callErr := b.lib.fn("mpv_render_context_render").integer(unsafe.Pointer(&renderer), unsafe.Pointer(&pp))
		runtime.KeepAlive(params)
		runtime.KeepAlive(data)
		runtime.KeepAlive(format)
		if err := b.lib.err(code, callErr); err != nil {
			b.recordRenderError(err)
			if callErr != nil {
				return
			}
			continue
		}
		if err := b.lib.fn("mpv_render_context_report_swap").call(nil, unsafe.Pointer(&renderer)); err != nil {
			b.recordRenderError(err)
			return
		}
		for i := 3; i < len(data); i += 4 {
			data[i] = 255
		}
		img := &image.RGBA{Pix: data, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
		b.mu.Lock()
		if b.width == w && b.height == h {
			b.latest = img
		}
		b.mu.Unlock()
	}
}

// skipPicture takes libmpv's new picture without drawing it, so that libmpv
// goes on to the next. After broken the renderer cannot be called again.
func (b *mpvBackend) skipPicture(renderer unsafe.Pointer) (taken, broken bool) {
	skip, block := int32(1), int32(0)
	params := []mpvRenderParam{
		{Kind: mpvRenderParamSkipRendering, Data: unsafe.Pointer(&skip)},
		{Kind: mpvRenderParamBlockForTargetTime, Data: unsafe.Pointer(&block)}, {},
	}
	pp := unsafe.Pointer(&params[0])
	code, callErr := b.lib.fn("mpv_render_context_render").integer(unsafe.Pointer(&renderer), unsafe.Pointer(&pp))
	runtime.KeepAlive(params)
	if err := b.lib.err(code, callErr); err != nil {
		b.recordRenderError(err)
		return false, callErr != nil
	}
	if err := b.lib.fn("mpv_render_context_report_swap").call(nil, unsafe.Pointer(&renderer)); err != nil {
		b.recordRenderError(err)
		return true, true
	}
	return true, false
}

func (b *mpvBackend) recordRenderError(err error) {
	if err == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.renderErr == nil {
		b.renderErr = err
	}
}

func (b *mpvBackend) Close() error {
	close(b.stop)
	<-b.done
	b.cleanupInlineDir()
	return errors.Join(b.destroy(), b.renderErr, b.controlErr)
}
