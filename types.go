// Package ntvideo provides a Bubble Tea v2 video component. Media decoding and
// audio belong to the platform backend; terminal pixels belong to picture.
package ntvideo

import (
	"bytes"
	"errors"
	"image"
	"os"
	"time"

	"nimbleterminal.dev/ntpicture"
)

var (
	ErrUnsupported = errors.New("ntvideo: install mpv to play video (libmpv is unavailable)")
	ErrClosed      = errors.New("ntvideo: closed")
	// ErrBackendStalled is Status.Err while the media backend has not answered
	// for several seconds, such as libmpv blocked opening an audio device. The
	// Model recovers by itself if the backend answers later; Close does not
	// wait for it. See WithAudioOutput.
	ErrBackendStalled = errors.New("ntvideo: media backend is not responding")
)

type State string

const (
	Idle      State = "idle"
	Loading   State = "loading"
	Paused    State = "paused"
	Playing   State = "playing"
	Buffering State = "buffering"
	Ended     State = "ended"
	Failed    State = "failed"
	Closed    State = "closed"
)

// CellRect is relative to the visible terminal grid, with a zero-based origin.
// The containing application must keep it in sync with its composed layout.
type CellRect struct{ X, Y, Cols, Rows int }

type Caption struct {
	Source, Label, Language string
	// Data supplies inline UTF-8 SRT or WebVTT bytes (at most 4 MiB) when
	// Source is empty. Setting both Source and Data returns an error on Load.
	Data    []byte
	Format  CueFormat
	Default bool
}
type Source struct {
	URL      string    // Browser URL (including blob: and relative URLs) or a native local filename.
	Captions []Caption // WebVTT URLs or inline WebVTT in browsers; external files or inline SRT/WebVTT natively.
}
type Track struct {
	ID, Label, Language string
	Kind                string // audio, descriptions, subtitles, or captions
	Selected            bool
}
type Status struct {
	// CaptionCuesAvailable reports a loaded timestamped timeline for the selected
	// track when WithCaptionEvents is enabled. Cue errors do not stop playback.
	CaptionCuesAvailable bool
	CaptionCueErr        error
	cueData              *cueSnapshot
	// captionFiles is an immutable backend snapshot: track ID to external path,
	// or an empty path for embedded subtitles. It never crosses the public API.
	captionFiles map[string]string
	// CaptionText is the current plain subtitle text from the native backend.
	// Bitmap subtitles and browser playback do not supply text here.
	CaptionText                string
	State                      State
	CurrentTime, Duration      time.Duration
	Width, Height              int     // Decoded source dimensions when reported by the backend; zero otherwise.
	FPS                        float64 // Container frame rate when reported by the backend; zero otherwise.
	Volume                     float64 // 0..1
	Muted                      bool
	AudioTracks, CaptionTracks []Track
	Err                        error
}
type CapabilitySet struct {
	Playback, Audio, Captions, AudioTrackSelection bool
	DOM                                            bool
	Reason                                         string
}

// Capabilities reports compiled/environment support, not support for every codec
// or permission to autoplay. A successful load is still required.
func Capabilities() CapabilitySet { return platformCapabilities() }

type config struct {
	frameTransform                FrameTransform
	scrubber                      bool
	fit                           FitMode
	renderMode                    RenderMode
	source                        Source
	bounds                        CellRect
	volume                        float64
	muted, loop, autoplay         bool
	nativeControls                bool
	nativeCaptionOverlay          bool
	hostCaptionOverlay            bool
	captionEvents                 bool
	host, description, transcript string
	z                             int
	poster                        image.Image
	kittyMedium                   ntpicture.KittyMedium
	teaImages                     bool
	session                       *ntpicture.TerminalSession
	nextID                        func() (int, error)
	libraryPath                   string
	limits                        Limits
	disableHW, disableAudio       bool // Player only
	noAudioOutput                 bool
	useWorker                     bool
	worker                        WorkerConfig
	workerStart                   workerStarter
	stream                        *os.File // the worker's pipe to play instead of a file (LoadStream)
	live                          bool     // a live stream: the newest picture, not every picture (LoadStream)
}
type Option func(*config)

func WithSource(url string) Option { return WithMedia(Source{URL: url}) }
func WithMedia(s Source) Option    { return func(c *config) { c.source = cloneSource(s) } }
func WithWidth(n int) Option       { return func(c *config) { c.bounds.Cols = n } }
func WithHeight(n int) Option      { return func(c *config) { c.bounds.Rows = n } }
func WithAutoplay(v bool) Option   { return func(c *config) { c.autoplay = v } }
func WithLoop(v bool) Option       { return func(c *config) { c.loop = v } }
func WithMuted(v bool) Option      { return func(c *config) { c.muted = v } }
func WithVolume(v float64) Option  { return func(c *config) { c.volume = volume(v) } }

// WithAudioOutput(false) plays native media without opening an audio device,
// through libmpv's null output (the default is true). Audio is still decoded,
// so the position advances and audio tracks can be selected, but nothing is
// heard; Volume and Muted keep the host's settings. Use it where no one
// listens, or where opening a device can block libmpv, such as a Linux host
// over SSH or in a container with PipeWire or PulseAudio installed but no
// audio session (see ErrBackendStalled). It has no effect in browsers, and
// WithWorker playback is always silent.
func WithAudioOutput(enabled bool) Option { return func(c *config) { c.noAudioOutput = !enabled } }

// WithHost selects the registered browser terminal host. It has no native effect.
func WithHost(id string) Option         { return func(c *config) { c.host = id } }
func WithDescription(s string) Option   { return func(c *config) { c.description = s } }
func WithTranscript(url string) Option  { return func(c *config) { c.transcript = url } }
func WithPoster(img image.Image) Option { return func(c *config) { c.poster = img } }
func WithZIndex(z int) Option           { return func(c *config) { c.z = z } }

// WithKittyMedium selects how native Kitty frames are transmitted. The default is
// ntpicture.KittyMediumSharedMemory, which hands raw RGBA to a local terminal
// through a shared buffer and skips PNG encoding; picture falls back to direct
// transmission unless the terminal answers its shared-memory probe. Pass
// ntpicture.KittyMediumDirect to always stream frames through the tty.
func WithKittyMedium(m ntpicture.KittyMedium) Option { return func(c *config) { c.kittyMedium = m } }

// WithTeaImages lets native auto and raster rendering select Sixel or iTerm2
// inline graphics through Bubble Tea's tea.View.Images when Kitty graphics are
// unavailable and Bubble Tea's ImageSupportMsg reports Sixel or iTerm2 support.
// When enabled, append Model.TeaImages (or Model.TeaImagesAt) to tea.View.Images.
// It has no effect on browser DOM playback.
func WithTeaImages(enabled bool) Option { return func(c *config) { c.teaImages = enabled } }
func cloneSource(s Source) Source {
	if s.Captions == nil {
		return s
	}
	caps := make([]Caption, len(s.Captions))
	for i, c := range s.Captions {
		c.Data = bytes.Clone(c.Data)
		caps[i] = c
	}
	s.Captions = caps
	return s
}
func volume(v float64) float64 {
	if v != v {
		return 1
	}
	return max(0, min(1, v))
}

// WithTerminalSession shares discovery with the host. The host initializes,
// updates and closes this session; ntvideo never closes a supplied session.
func WithTerminalSession(s *ntpicture.TerminalSession) Option {
	return func(c *config) { c.session = s }
}

// WithImageIDAllocator shares a positive 24-bit Kitty ID allocator with the host.
// The default is ntpicture.NextImageID.
func WithImageIDAllocator(f func() (int, error)) Option { return func(c *config) { c.nextID = f } }

// WithLibraryPath selects an explicit trusted libmpv shared library. Worker
// playback forwards the resolved file through private settings and grants it
// read access. Dependencies must be in permitted runtime directories. Empty uses
// platform defaults. Loading happens only when media is first sampled.
func WithLibraryPath(path string) Option { return func(c *config) { c.libraryPath = path } }
func WithLimits(l Limits) Option         { return func(c *config) { c.limits = l } }

// WithNativeControls enables the browser's native video controls (default true).
// When false, the video is out of the focus order and ignores pointer input;
// the host must provide keyboard controls. WithScrubber still works normally.
// This option has no effect on native terminal playback.
func WithNativeControls(enabled bool) Option { return func(c *config) { c.nativeControls = enabled } }
