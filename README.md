# ntvideo

**[Try the live browser demo](https://nimbleterminal.github.io/ntvideo/)**

A Bubble Tea v2 video component for Golang Terminal applications. Browsers use a
real HTML video element; native builds load libmpv at runtime for playback and
`ntpicture.Picture` for Kitty graphics or
half-block rendering. Audio belongs to the browser or the OS media backend.

This is an experimental MVP, with a portable public API offering native and browser playback.

For v0.12.0 changes, see the [changelog](CHANGELOG.md) and
[migration guide](MIGRATING.md). Hosts upgrading from v0.1.0 must also account
for the v0.2.0 `Model.Close` API change.

## Use

```go
import "nimbleterminal.dev/ntvideo"

v := ntvideo.New(
    ntvideo.WithSource("demo.mp4"),
    ntvideo.WithWidth(60),
    ntvideo.WithHeight(20),
    ntvideo.WithFit(ntvideo.FitContain),
    ntvideo.WithScrubber(true),
    ntvideo.WithDescription("A demonstration of the product"),
)
```

The component follows `ntpicture.Picture`'s pointer-mutating convention:

- Return `v.Init()` from the parent model's `Init`.
- Forward **every** Bubble Tea message to `v.Update(msg)` and run its returned command.
- Compose `v.View()` into the parent's `tea.View.Content` (or draw directly onto a `uv.Screen` / `lipgloss.Canvas` with `v.Draw(scr, area)`). When `WithTeaImages(true)` is enabled for Sixel/iTerm2 fallback, also append `v.TeaImages()` to `tea.View.Images`.
- Call `v.Play()`, `v.Pause()`, `v.Seek(duration)`, `v.SetVolume(0.5)`, or
  `v.SetMuted(true)` on the Tea event loop. They queue work in call order; they
  need no returned command. State is asynchronous: read `v.Status()` or consume
  `ntvideo.EventMsg`, emitted when `Status` changes, using its ID to distinguish widgets.
  Both expose independent track slices. Samples from before a seek, load, or
  caption-track change cannot replace the current status or emit stale events.
- Run commands returned by `SetBounds`, `SetSize`, and `SetVisible`. Positions
  are zero-based terminal **cells**, relative to the host's visible grid.
- Before quitting, return `tea.Sequence(v.Close(), tea.Quit)`. Also defer
  `v.Close()` around `Program.Run()` to release resources on cancellation and
  errors (terminal output requires running the returned command). `Shutdown`
  remains an alias for `Close`. `Close` now returns `tea.Cmd`, not `error`.

The parent owns keyboard bindings and focus policy. `Focus`, `Blur`, and
`Focused` let it track selection; the component does not intercept global keys.
The example maps space, arrows, mute, and volume controls.

Native seeks requested while a file is loading are held until mpv reports the
file loaded. The latest target wins, without changing the paused/playing state;
loading another source discards the previous target. Hosts can restore a saved
position immediately after `Load`, without waiting for `Status().Duration`.

Fit modes are `FitContain` (letterbox), `FitCover` (center crop), and `FitFill`
(stretch). Contain is the default. `v.SetFit(ntvideo.FitCover)` changes fit without
restarting playback; run its returned command. Press **f** in the example to cycle
through all three modes, including while paused. Fit applies within the widget
rectangle. Press **Enter** in the example to toggle between the fixed 60×20
region and the available terminal area; the status shows the current dimensions.

`WithScrubber(true)` reserves the last row **inside** the widget's configured
height for a progress bar and elapsed/total time. Click the bar to seek, or drag
the thumb and release to seek to the previewed time. The parent must set
`tea.View.MouseMode = tea.MouseModeCellMotion`, forward mouse messages to
`v.Update`, and keep `SetBounds` aligned with the widget's actual position.
The example already does this. Unknown durations disable seeking; small widths
omit timestamps. Hiding or resizing the widget cancels an active drag. Browser
native controls are enabled by default; hosts can opt out as described below.

## Glyph or raster rendering

Native rendering defaults to `auto`: Kitty raster graphics when detected (or
Sixel / iTerm2 inline graphics via `tea.View.Images` when `WithTeaImages(true)`
is enabled), otherwise ANSI half-block glyphs. Choose a mode on startup:

```sh
task video -- --render glyph '/path/to/video.mp4'
task video -- --render raster '/path/to/video.ogg'
task video -- --render sixel '/path/to/video.mp4'
task video -- --render iterm2 '/path/to/video.mp4'
```

`--render` (`-r`) accepts `auto` (default), `glyph`, `raster` (best detected graphics
protocol), or an explicit protocol override (`kitty`, `sixel`, or `iterm2`);
single-dash options remain accepted.
Press **r** in the native player to cycle auto → glyph → raster. Raster requires
a Kitty-, Sixel-, or iTerm2-graphics-compatible terminal (Sixel and iTerm2
require `WithTeaImages(true)`, which the example enables). While detection is pending, video stays
in glyph mode and switches automatically when support is confirmed. Unsupported
terminals keep glyph playback without a playback error. The status shows the requested mode and
active transport. Switching also redraws a paused frame.

Hosts can use `WithRenderMode(ntvideo.RenderGlyph)` at construction, or return
`v.SetRenderMode(ntvideo.RenderRaster)` from Update. `RenderAuto` restores
detection. Pass `WithTeaImages(true)` and append `v.TeaImages(occluders...)` (or
`v.TeaImagesAt(x, y, occluders...)`) to `tea.View.Images` to render high-resolution
Sixel or iTerm2 frames on terminals without Kitty graphics; built-in plain
captions are clipped out automatically alongside any modal/dialog occluders.
`*Model` also implements `uv.Drawable` (`Draw(scr uv.Screen, area uv.Rectangle)`)
to composite directly onto `uv.Screen` and `lipgloss.Canvas` while preserving
underlying cell backgrounds. These options affect native terminals; browsers use HTML video.

Use `WithFrameTransform(func(image.Image, time.Duration) image.Image)` to process
decoded native frames before glyph conversion or Kitty encoding. The timestamp
is the sampled media position. The callback runs in the sampling command, off
the UI loop; keep it prompt, avoid mutable UI state, and make shared callbacks
safe across models. Treat both input and output images as immutable: allocate a
new image to change pixels, or return the input or nil to leave it unchanged.
Call `v.SetFrameTransform(f)` on the Tea loop to replace processing, or pass nil
to disable it. Continue forwarding messages and running `Update` commands;
pending samples and picture preparation are invalidated, and the next sample
redraws even while paused. Browser DOM playback, posters, and headless frame
extraction do not use this callback.

## Host integration and lifecycle

Playback starts **paused on the first frame, with sound enabled**. The host owns
Space and all other keys. `WithAutoplay(true)` opts into automatic playback.
`SetVisible(false)` pauses playback and hides the picture; showing it again does
not resume sound. Call `Play()` explicitly to resume. Browser overlays also pause
when their host, document, or visible region disappears.

`Position()`, `Duration()`, and `Status()` expose timing for a host-owned seek bar.
The built-in scrubber is optional. Native frame preparation is asynchronous for
both glyphs and Kitty. Sampling waits for `ntpicture.PresentedMsg`; generation
checks discard stale work after seeking, resizing, hiding, or loading. Image IDs
come from `ntpicture.NextImageID`, with stable IDs for unchanged frame geometry.

Share the same terminal session and allocator with other pictures:

```go
session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{})
v := ntvideo.New(
    ntvideo.WithTerminalSession(session),
    ntvideo.WithImageIDAllocator(ntpicture.NextImageID),
    ntvideo.WithSource("movie.mp4"),
)
// Host Init: return tea.Batch(session.Init(), v.Init())
// Forward all terminal and picture messages to v.Update and run its commands.
// The host closes session after all its components are finished.
```

`Keep()` releases playback resources and leaves the last committed frame on the
current screen. `KeepOnMainScreen()` does the same while leaving the alternate
screen: set the host view's `AltScreen` to false, include `v.View()` in that final
view, and return `tea.Sequence(v.KeepOnMainScreen(), tea.Quit)`. Continue forwarding
late messages to `Update`, including after closing. Closing after Keep preserves
the retained picture. `Release() error` stops only media resources, without
terminal output; use Close/Keep for the complete picture lifecycle.

These close the media backend before they return, and `Release` returns its
close error. If a backend call is running, they wait for it up to a 250 ms
grace; a backend still busy after that, such as a stuck libmpv, is closed once
its call returns, so quitting never freezes the host. A sample that has not
returned after five seconds sets `Status().State` to `Failed` with
`ErrBackendStalled`, and an `EventMsg` reports it; the Model recovers by itself
if the backend answers later.

## Headless metadata, transcripts, and frames

These APIs need no terminal, libmpv, or audio device. `Probe` uses **ffprobe**;
container subtitle extraction, frames, covers, and waveforms also use **ffmpeg**. Sidecar
parsing needs neither tool. File APIs accept local regular files only, disable
network protocols in external tools, bound their output, and impose a 15-second
default deadline for the whole operation (also honoring context cancellation).

```go
info, err := ntvideo.Probe(ctx, "movie.mp4", ntvideo.HeadlessOptions{})
// info: Duration, Width, Height, VideoCodec, AudioCodec, HasAudio, HasCover,
// SampleRate, Channels, BitRate, Tags, Subtitles
frame, err := ntvideo.FrameAt(ctx, "movie.mp4", time.Second, ntvideo.HeadlessOptions{})
// frame is an owned image.Image, suitable for PNG output, thumbnails or WithPoster.
```

Opt into OS confinement for ffprobe/ffmpeg with ntmediabox:

```go
opts := ntvideo.HeadlessOptions{Sandbox: &ntvideo.HeadlessSandbox{}}
info, err := ntvideo.Probe(ctx, "movie.mp4", opts)
```

The same option applies to `FrameAt`, `Frames`, `Cover`, `Waveform`, and container
`Cues`. Each tool can read the input and runtime libraries, but has no writable
paths or network access. OS enforcement is required unless the host explicitly
sets `AllowUnsandboxed`.
Linux hosts must install `ntconfine-stage` beside their executable, or set
`HeadlessSandbox.StagePath`; macOS uses sandbox-exec. A nil `Sandbox` keeps direct
tool execution. Sidecar `Cues` and `ParseCues` still parse bounded text in the
calling process. Deadlines, output limits, sparse seeks, and image ownership
apply in both modes.

`HeadlessOptions` accepts `Limits`, `Timeout`, and trusted executable paths
`FFprobe`/`FFmpeg`. Missing tools and timestamps at/past EOF return errors. The
viewer does not automatically spawn FFmpeg for a fallback; a host can obtain a
poster with FrameAt and pass it through WithPoster. Without a poster or libmpv,
the widget shows “install mpv to play video”.

### Audio covers and waveforms

For music, `Probe` also reports `HasCover`, `SampleRate`, `Channels`, `BitRate`,
and `Tags` (`Title`, `Artist`, `Album`, `Track`, `Date`, `Genre`: plain text of
at most 256 runes, with escapes and bidirectional controls removed). An attached
picture is a cover, not video, so `FrameAt` and `Frames` fail with "source has
no video" for audio that has only a cover.

```go
cover, err := ntvideo.Cover(ctx, "song.flac", ntvideo.HeadlessOptions{})
if errors.Is(err, ntvideo.ErrNoCover) {
    // no attached picture: draw a waveform or a card instead
}
levels, err := ntvideo.Waveform(ctx, "song.flac", 1024, ntvideo.HeadlessOptions{})
// levels: 1024 loudness values, each 0..1, the loudest scaled to 1
```

`Cover` decodes the first attached picture with ffmpeg and returns `ErrNoCover`
when there is none. A cover over 32 Mi pixels is an error before decoding
(`Probe` still succeeds). Other artwork, even 3000×3000 or more, is scaled
down by ffmpeg (never up, aspect kept) to fit `MaxFrameWidth`×`MaxFrameHeight`,
2048 each by default. `Limits` apply to the scaled picture. A 64×64 cover fits
1920×1080 limits even with the default box. To fit larger artwork inside HD
limits, set `MaxFrameWidth` and `MaxFrameHeight` to 1920 and 1080.

`Waveform` returns 1..4096 equal slices of the first audio stream's loudness,
all zeros for silence. FFmpeg decodes the entire stream, so long recordings
can exceed the default 15-second deadline. Increase `HeadlessOptions.Timeout`
if needed. The 2 MiB output cap still applies. At the minimum envelope rate
of 8 Hz it holds about 18.2 hours. Exceeding either limit returns an error.

Pass the cover or a rendered waveform to `WithPoster` or `Model.SetPoster`.
A late poster cannot replace a pending or displayed video frame. A native
audio-only source never presents a video frame, so the poster stays on screen
(read `Status().State`, not `Ready()`, for audio). `Load` shows the recorded
poster again, or clears the picture when there is none, so the previous source's
last frame never stays up; call `SetPoster` after `Load` for different art. In
browsers the poster is the `<video>` element's own, which the browser also
keeps for audio.

### Subtitle discovery and transcripts

`info.Subtitles` lists each subtitle stream's `Index` (subtitle ordinal for
`0:s:N`), `StreamIndex` (absolute container index), `Codec`, `Language`, `Title`,
`Default`, and `Forced`. Titles fall back to the container's handler name when
there is no title tag. Use the subtitle ordinal to select a transcript:

```go
cues, err := ntvideo.Cues(ctx, "movie.mp4", ntvideo.HeadlessOptions{
    SubtitleStream: 0, // First subtitle stream; choose via Probe's Subtitles list.
})
// After checking err, print a transcript for --text or an LLM:
for _, cue := range cues {
    fmt.Printf("%s --> %s\n%s\n\n", cue.Start, cue.End, cue.Text)
}
```

`Cues` reads `.srt`/`.vtt` files directly and converts container subtitle streams
to WebVTT with FFmpeg. It returns `ErrNoSubtitles` for containers without subtitle
streams and `ErrSubtitleNotText` for known bitmap subtitle codecs; it does not
perform OCR or speech recognition. Other unsupported codecs return FFmpeg errors.
These headless transcripts do not automatically enable embedded native playback
cue events. `TrackID` is the chosen subtitle ordinal, independently of libmpv IDs.

For an existing reader, use the exported parser or indexed timeline:

```go
cues, err := ntvideo.ParseCues(reader, ntvideo.CueAuto)
// Or ntvideo.CueSRT / ntvideo.CueWebVTT to enforce a specific format.
timeline, err := ntvideo.ParseCueTimeline(reader, ntvideo.CueAuto)
// Or ntvideo.ParseCueTimelineConfined(ctx, reader, ntvideo.CueAuto, workerCfg)
// to parse untrusted SRT/WebVTT inside an OS-confined ServeWorker helper.
active := timeline.ActiveAt(1500 * time.Millisecond)
cursor := ntvideo.NewCueCursor(timeline, "0")
events := cursor.Observe(pos, duration, loop)
```

The parser and transcript extraction accept at most 4 MiB and 10,000 cues, with
4096 sanitized plain-text runes per cue. IDs are stable ordinals in file order;
multiline text and timestamps are retained, while styling is stripped. Inputs
must be UTF-8; WebVTT timestamp maps are unsupported. Errors return no partial
transcript. `ParseCues` leaves its reader open; callers own cancellation of a
blocking reader. It leaves `TrackID` empty because no stream was selected.

### Batch thumbnails

```go
frames, err := ntvideo.Frames(ctx, "movie.mp4", []time.Duration{
    10 * time.Minute, 40 * time.Minute, 90 * time.Minute,
}, ntvideo.HeadlessOptions{MaxFrameWidth: 640, MaxFrameHeight: 360})
```

`Frames` uses one probe and one FFmpeg process, with a separate input-side seek
for each distinct timestamp. It decodes near the requested times rather than
scanning the intervening movie, scales before PNG encoding, and returns owned
images in request order. Duplicate timestamps produce independent images.
Codec decoding may still require full-resolution source frames.

The default output box is 640×360, preserving frame aspect ratio without
upscaling. Batches accept up to 16 requests and a total output bounding-box budget
of 16 Mi pixels. Source file/resolution `Limits` still apply before scaling;
increase those explicitly for larger sources. Negative timestamps mean zero;
timestamps at/past EOF fail the entire batch. Empty requests launch no tools.
`FrameAt` accepts the same output-size options and shares the bounded extraction
path; with both dimensions zero it retains the source size. A zero dimension in
an explicitly resized request uses that dimension's 640×360 default.

## Playback without a terminal

`Player` plays local files for hosts that present frames themselves, such as a
compositor or a sandboxed worker. It needs libmpv but no terminal or Bubble Tea,
and libmpv is not loaded until the first `Load`.

```go
p := ntvideo.NewPlayer(ntvideo.PlayerOptions{DisableHardwareDecoding: true, DisableAudio: true})
defer p.Close()
if err := p.Load("movie.mp4"); err != nil {
	return err
}
if err := p.Play(); err != nil {
	return err
}
frame, err := p.Frame(640, 360) // nil until there is a new frame
```

Files load paused. Poll `Frame` at your own rate: it returns the newest opaque
`*image.RGBA` frame scaled to fit and advances playback state itself, so an error
it returns is not reported again by `Status`. `PlayerOptions` also supports
`Worker` (confined `ntmediabox` out-of-process decoding), `Loop`, `CaptionEvents`,
and `SuppressSubtitles`; `Player` exposes `LoadSource`, `SelectTrack`,
`SetSuppressSubtitles`, `CueTimeline`, and single-frame `Step` (`frame-step` on
in-process native playback). A host that confines an in-process `Player` itself
must leave libmpv and its dependencies readable, because they load at the first `Load`.

## Task runner

The Taskfile follows the sibling ntcharts repositories: `default` builds,
`build-ex-*` writes to `bin/`, and `build-wasm-site` / `serve-wasm-site` manage
the browser example. Run `task list` for all tasks.

```sh
task                                      # library + native libmpv player
task video -- '/path/with spaces/movie.mp4' # build and play (aliases: player, run)
task build-fallback                       # compatibility name; runtime loader build
task test -- -race                        # both Go modules
task test-native -- -race                 # both modules; media tests are opt-in
task test-media SOURCE='/path/to/movie.mp4'
task ci                                  # portable preflight, no source rewrites
task ci-native                           # libmpv + real playback checks
task ci-full                             # also Chrome (run task dev-deps first)
task vet
task go-tidy

task serve-wasm-site                      # copy a video to dist/demo.mp4 first
PORT=9090 task serve-wasm-site             # custom port
task build-pages                          # dist/ for GitHub Pages; generates a demo clip if absent
task test-web
task test-wasm                            # DOM backend tests under Node
task dev-deps                             # install browser test dependencies
task test-browser                        # generates its own 4-second test clip

task clean                               # preserves user media in dist/
```

Native builds use goffi and support `CGO_ENABLED=0` on macOS, Linux, and Windows
(amd64/arm64). libmpv is needed only at playback time, not to start the host.
No purego dependency is added. Browser integration tests require installed
Chrome and FFmpeg with libx264. Build tasks do not automatically update or tidy
module dependencies.

`task ci` fails on formatting, untidy modules, checksum mismatches, whitespace,
race-test failures, vet errors, JavaScript syntax/test failures, or build failures.
It checks both Go modules, vets WASM, builds Linux/Windows players with `CGO_ENABLED=0`, and
assembles the WASM demo. It requires Go with race-detector support, Git, Node/npm,
and a POSIX shell; it does not require libmpv, FFmpeg, Chrome, or Playwright.
It writes only build outputs/caches and does not run formatting or module fixes.
Use `task fmt` or `task go-tidy` to fix their respective checks.

`task ci-native` adds runtime-loader builds/vet/race tests and playback tests using a
generated FFmpeg clip. `task ci-full` runs both preflights plus the Chrome
integration suite. Missing dependencies fail explicitly rather than skipping
checks. GitHub Actions runs `task ci` and `task ci-native` on every push and pull
request, runs the Chrome suite in a separate job, and publishes the browser demo
to GitHub Pages from `main` with `task build-pages`.

## Native example

Go 1.27.0 or newer is required.

```sh
# macOS
brew install mpv
# Debian/Ubuntu: the mpv player package alone does not supply libmpv.
sudo apt install libmpv2 ffmpeg
```

On Windows, install a trusted libmpv DLL. FFmpeg is needed for headless metadata
and frame extraction, not native playback. Then run:

```sh
cd examples/player
go run . /path/to/demo.mp4
```

The example starts as a bordered player filling the terminal, with a filename
header and a control panel beneath the video. Click Play/Pause, ±5s, fit, and size
buttons. Volume has clickable −/+ buttons, a draggable slider, a percentage, and
Mute/Unmute. Keyboard controls remain available.

Press Enter for the centered small player with a 60×20 video/scrubber region
(19 video rows and one scrubber row), or Enter again to expand. Borders and
controls add two columns and eight rows. Both layouts shrink with the terminal;
windows smaller than 28×12 show a resize hint. Press space to play. Kitty support is probed by picture; other terminals use
half-blocks. Under tmux, enable passthrough as required by ntpicture.
Native audio plays on the machine running the Go process, including over SSH.

Kitty frames use shared memory by default. picture asks the terminal whether it
can read a shared buffer; when it answers OK, each frame is a raw RGBA copy into
a private object (random name, mode 0600) and only a short command crosses the
tty. That skips a PNG encode of roughly 14 ms per 960×540 frame and hundreds of
kilobytes of stream bandwidth. Terminals without shared memory, remote sessions,
and sandboxes that cannot share a namespace fall back to direct PNG frames
automatically. The player status line shows the active transport, which
`Model.Transport()` also reports (`kitty/shm`, `kitty/png`, `kitty/rgba`, `sixel`, `iterm2`, `glyph`, `dom`).
`WithKittyMedium(ntpicture.KittyMediumDirect)` forces direct transmission. The example enables `WithTeaImages(true)` so Sixel and iTerm2 terminals render raster frames automatically.

No build tag, C compiler, mpv headers, or pkg-config is required. The loader
searches for libmpv's platform library names (and standard Homebrew paths on
macOS). `WithLibraryPath` selects a trusted explicit library. An unavailable
library is reported through `Status.Err` as `ErrUnsupported`, without preventing
the host from starting. `Capabilities()` reports backend support for this build;
it deliberately does not load libmpv. Successful playback is the runtime check.

libmpv opens the platform's audio device when media loads. On Linux it tries
PipeWire, then PulseAudio, ALSA and others; where their libraries are installed
but no audio session runs (a server over SSH, a container, CI), that probe can
block libmpv, and the Model reports `ErrBackendStalled`. Where no one listens,
pass `WithAudioOutput(false)`: audio is decoded and timed but sent to libmpv's
null output, so no device is opened. `WithWorker` playback is always silent.

## Browser example

Try the [hosted demo](https://nimbleterminal.github.io/ntvideo/), or run it locally:

```sh
./scripts/build-web.sh
cp /path/to/browser-compatible.mp4 dist/demo.mp4
node scripts/serve-web.mjs
# Open http://localhost:8080/index.html
```

The included local server supports byte ranges for seeking. Use another range-capable
static server if preferred.

Use **Open file…** in the browser header (press **o** / `[ Open ]` in the player, or
drop a local video file onto the page) to play a local clip without uploading it,
or pass `?source=https://example.com/movie.mp4` for another URL. Server policies,
codec support, range requests, and cross-origin caption access must permit that
source. `Source.URL` also accepts relative same-origin URLs and `blob:` URLs
created by the host for embedded or dropped files. ntvideo assigns the URL to the
video element; it does not fetch or copy the bytes. The **host owns each blob URL**
and calls `URL.revokeObjectURL(url)` after `Close()` has removed the video (or after
replacing the source). ntvideo never revokes URLs. Native sources remain local
files only.

Browser-native controls are on by default. Use `WithNativeControls(false)` when
the terminal owns input: the video has no native controls, `tabIndex=-1`, and
`pointer-events: none`. The host **must provide accessible keyboard controls**
and an appropriate description; the video retains its `aria-label` and the
surface retains its `role=status` text. `WithScrubber(true)` still draws and handles
the terminal scrubber row from `Status`, including click-and-drag seeking.
The example uses this mode: click the terminal and press Space to play/pause,
or use its terminal controls. Autoplay and programmatic play can be rejected by
browser policy; rejection is reported through `Status.Err`.

The build exports Booba's (`nimbleterminal.dev/booba`) pinned browser assets,
including `wasm_exec.js`, the `ntwebterm` runtime, and third-party notices, with
`go tool booba-assets --no-index dist`. The library does not depend on Booba; the
example's separate module does. Upstream `charm.land/bubbletea/v2` (v2.3.0+)
supports `js/wasm` directly, so no `bubbletea` `replace` directive is needed in
`go.mod`.

Publish the browser module without depending on the player or Booba:

```go
// In the host module's go.mod (alongside its ntvideo requirement):
tool nimbleterminal.dev/ntvideo/cmd/ntvideo-assets
```

```sh
go tool ntvideo-assets dist --force
# Refresh assets whenever the host upgrades ntvideo.
# Omit --force to preserve existing files.
```

```html
<script type="module">
  import {registerBoobaHost} from './ntvideo/surface.js';
  // After await booba.init(), before starting WASM:
  const unregister = registerBoobaHost('terminal', booba);
  // Register before starting WASM; call unregister when disposing the terminal.
</script>
```

`registerBoobaHost` accepts the initialized `BoobaTerminal` instance. It measures
CSS cells and clips to the terminal canvas/container, tracks page movement and
resize, and hides/pauses video in scrollback or outside the alternate screen.
Other terminal hosts can use `registerHost(id, measure)`. The global bridge is
`ntvideoHost`; `ntchartsVideoHost` remains an alias for older WASM clients.
Construct the widget with `WithHost("terminal")` to match the registered ID.

`nimbleterminal.dev/ntvideo/web.Assets` is also an embedded `fs.FS` for hosts that
serve assets directly. It contains runtime files only.

Load `ntvideo/surface.js` and register a host before initializing the widget. See
`web/index.html` for the Booba integration. The host measures the content
canvas in CSS pixels and supplies clipping and visibility. Applications must
call `SetBounds` whenever layout changes; strings alone cannot reveal a widget's
location in an arbitrarily composed terminal view.

The supplied host supports the alternate screen, hides overlays while viewing
scrollback, and tracks viewport resizing and page movement. Arbitrary inline
scrollback anchoring/reflow is **not** implemented. Such hosts must track an
anchor or return `visible: false` when placement is uncertain. Modal interfaces
must hide covered widgets or coordinate z-index with the host.

## Accessibility and capabilities

The example uses **c** to toggle captions (restoring the last selected track)
and **C** to open the caption menu. Use Up/Down and Enter to select a track or
Off; Esc cancels. The **CC on/off** button opens the same menu when space allows.
Opening the menu pauses and hides video; closing it does not resume playback.

Supply external captions explicitly, or select embedded native subtitle tracks:

```sh
task video -- --captions '/path/to/english.vtt' --captions '/path/to/spanish.srt' '/path/to/movie.mp4'
```

For the browser example, use
`?source=demo.mp4&captions=english.vtt&captions=spanish.vtt` (URL-encode paths
as needed). Browser sidecars must be WebVTT and satisfy browser access rules.
The example does not mark a sidecar as the default; use the menu to choose.

For native playback, press **t** to switch between backend-rendered captions and
plain terminal text over the video, independently of the video's **r** rendering
mode. Start with terminal text using:

```sh
task video -- --caption-render text --captions '/path/to/subtitles.srt' '/path/to/movie.mp4'
```

The text overlay uses up to three centered, wrapped lines with a black background
above the scrubber. It works with glyph video and Kitty placeholders. Text comes
from libmpv's active cue, so playback, pause, and seek retain subtitle timing.
`WithNativeCaptionOverlay(true)` and `SetNativeCaptionOverlay(bool)` expose this
option to hosts; the setter queues work like `Play`. Hosts that render their own
animated terminal captions can use `WithCaptionRenderMode(ntvideo.CaptionRenderHost)`
(suppressing libmpv burned-in subtitles without drawing the built-in plain box),
check `Model.Ready()` for first-frame readiness, and composite styled cells with
`OverlayCells` and `SpliceRows` without disturbing adjacent Kitty placeholders.
`Caption.Data` (with optional `Caption.Format`) accepts bounded inline UTF-8
SRT/WebVTT bytes when `Caption.Source` is empty. Browsers retain their HTML
caption rendering. Bitmap subtitle tracks have no text equivalent; use backend
rendering for those. ASS styling and positioning are omitted in terminal text mode.

`WithMedia(ntvideo.Source{URL: ..., Captions: []ntvideo.Caption{...}})` adds caption
tracks. Browsers use WebVTT `<track>` elements and native video controls. Native
libmpv accepts external subtitle files and renders subtitles into the image.
`Status` exposes audio/caption tracks; `SelectAudioTrack` and
`SelectCaptionTrack` select them (an empty caption ID disables captions).
Audio-description tracks are ordinary selectable media audio tracks; native
metadata identifies them when available. Browser audio-track selection is
feature-detected and may be unavailable.

`WithDescription` labels browser video and status; `WithTranscript` exposes a
browser transcript link. Terminal applications should present descriptive status
and transcript links as ordinary text beside the image. Burned-in native
subtitles are not screen-reader text. There is no synthesized audio description.
Use headless `Cues` to extract a timestamped transcript from text subtitles; it
does not transcribe audio. `Status.CaptionText` exposes the current native
plain-text cue (sanitized and bounded), and cue changes emit `EventMsg` even
while paused. It is empty between cues, for bitmap subtitles, and in browsers.
Hosts can use it in their own terminal text or accessibility interface.

### Caption cue events

Opt in with `WithCaptionEvents(true)` to receive `CaptionCueMsg` on the Tea loop.
Each event contains `VideoID`, `SourceID`, `Cue` (`ID`, `TrackID`, `Start`, `End`,
`Text`), `Kind` (`CueEnter`/`CueExit`), and `Reason`. A cue may contain multiple
lines. Consecutive cues with identical text still have distinct IDs.

```go
// Parent Update: keep forwarding messages and run actions as commands.
cmd := m.video.Update(msg)
if event, ok := msg.(ntvideo.CaptionCueMsg); ok &&
    event.VideoID == m.video.ID() && event.Kind == ntvideo.CueEnter &&
    event.Reason == ntvideo.CuePlayback {
    cue := event.Cue
    return m, tea.Batch(cmd, func() tea.Msg {
        return handleCaption(cue) // Your application function returns a Tea message.
    })
}
return m, cmd
```

Also handle `CueLoad` and `CueTrackChange` enters if the action should run for a
cue already active when a file loads or a track is selected. The example above
intentionally runs only for boundaries crossed during playback.

| Operation | Cue events |
| --- | --- |
| Forward playback | Every crossed start/end, including short cues between samples; equal-time exits precede enters |
| Pause/hide | No repeated events for an unchanged active cue |
| `Seek` | Exit old cues with `CueSeek`; enter destination cues once the seek settles; skip intermediate cues |
| Caption selection/off | Exit old cues with `CueTrackChange`; enter any active cues on the new track |
| `Load` | Exit old-source cues with `CueLoad`; increment `SourceID`; enter active new-source cues when ready |
| `Close`/`Keep` | Exit active cues with `CueClose` through the returned command |
| Caption rendering toggle | No cue events |

Replay can emit the same IDs again. Deduplicate by `(VideoID, SourceID,
Cue.TrackID, Cue.ID)` for once-per-source actions. Native automatic loops replay
crossed boundaries across an observed wrap. Browser seek notifications, including
those generated by looping, reconcile destination cues with `CueSeek`. A complete
loop occurring between samples cannot be reconstructed. Delivery is asynchronous,
not a real-time clock or a persistent exactly-once queue. Commands returned by
event handlers may overlap; serialize application work if its order matters.

`Status.CaptionCuesAvailable` indicates that the selected track has a loaded cue
timeline; `Status.CaptionCueErr` reports parsing/limit errors without stopping
playback. Native events support explicitly supplied UTF-8 SRT and WebVTT files
(up to 16 parsed sidecars, 4 MiB and 10,000 cues each). WebVTT timestamp maps are
unsupported. Embedded native captions, ASS, and bitmap tracks still play through
libmpv but do not supply cue timelines. Native text display remains independent.
Browser events use loaded text-track cues; browser access rules still apply.
In-place edits to already loaded browser cues are not tracked; reload the source
to replace its timeline. Both backends sanitize and bound event text.

Try `task video -- --cue-events --captions subtitles.srt movie.mp4` to show the
event count in the demo header. The browser demo accepts `&cue-events=1` and also
logs the events to its developer console. These counts include enters and exits,
including seeks and track changes. Merely enabling events does not enable captions.
Execute the `Close`/`Keep` command to deliver final exits; `Release` alone only
queues them for a later `Update` or `Close`.

`WithPoster(image.Image)` supplies a fallback image. In browsers it becomes the
`<video>` element's `poster` (a PNG `blob:` URL that ntvideo owns and revokes
when it is replaced or the Model closes, scaled to fit 2048×2048), shown once a
source is loaded and kept on screen for audio-only sources; the DOM media
surface provides its own controls and status. `WithAutoplay`, `WithLoop`, `WithMuted`, `WithVolume`,
`WithAudioOutput`, `WithHost`, `WithZIndex`, and `WithKittyMedium` configure construction. Media format support
remains backend-specific.

## Security considerations

[SECURITY.md](SECURITY.md) is the perimeter for in-process playback, the
ntmediabox worker, and headless tools. In short: native media and external
captions must be local regular files. URLs, mpv
pseudo-protocols, UNC paths, devices and directories are rejected. libmpv starts
with `config=no`, `load-scripts=no`, `ytdl=no`, no default input bindings or OSC,
no automatic subtitle/audio discovery, and `access-references=no`. FFmpeg
protocol allowlists restrict nested inputs to `file` as well. Browser sources
retain normal browser URL/CORS/CSP behavior; native file limits do not apply to
the DOM backend.

`WithLimits(Limits{...})`, or `PlayerOptions.Limits`, bounds native files and
source dimensions. Defaults are
2 GiB per file, 4096 per dimension, and 4096×2160 pixels. Headless operations use
the same defaults. Native dimensions are checked when metadata becomes available
and playback is stopped if they exceed limits. Presentation rasters are capped
at 960×540 pixels. These checks are **not a decoder sandbox**: native decoding
can allocate memory before metadata arrives, and files can change after checking.
For OS-confined out-of-process decoding, pass `WithWorker(WorkerConfig{...})` to
`New`, and run `ServeWorker` (or `NewWorkerDecoder`) in the helper process via
`nimbleterminal.dev/ntmediabox`. Worker playback runs with software decoding and
audio disabled (`DisableHardwareDecoding: true`, `DisableAudio: true`). The wire
carries bare filenames from a private staging directory. The process can also
read that directory, the resolved video file, and ntconfine's default library
and font directories. `WithLibraryPath` also grants read access to the resolved
libmpv file and forwards its path through private staged settings. Library
dependencies must be in permitted runtime directories. On macOS, the worker
also has read access to the system `/private/etc/ssl/openssl.cnf` file for
LibreSSL initialization. Connection failures include captured, bounded worker
stderr with terminal control characters stripped.
With `WithCaptionEvents(true)`, `ServeWorker` also parses staged SRT/WebVTT files
in a short-lived confined helper. The host accepts only bounded, versioned cue
metadata over ntmediabox and does not fall back to parsing sidecars itself.
Caption parsing or metadata errors appear as `Status.CaptionCueErr` without
stopping playback. Cue timelines are matched to explicit staged filenames, so
a missing sidecar cannot shift the mapping onto another track. Rebuild the worker
alongside the host when upgrading; custom
workers using only `NewWorkerDecoder` with `ntmediabox.Serve` do not serve cue
metadata. Use `ServeWorker` to support both protocols.

On macOS and Linux the worker also plays **bytes as they arrive**, for a host
that fetches live or segmented media itself. Drive the worker with an
`ntmediabox.Client` and call `OpenStream`, then write MPEG-TS, fragmented MP4, or
another container that can be read from start to end. The worker holds at most
32 MiB or 30 seconds ahead of the picture and keeps nothing it has played.
`Status` reports `Buffering` while bytes are late, except for a live stream (see
below), and `Ended` after the last one.
On macOS the host can also have a stream's sound. Handshake with
`ntmediabox.KindAV` instead of `KindVideo` (a host with its own dispatch sets
`PlayerOptions.StreamAudio`), and set `ClientOptions.OnAudioState` and `OnAudio`.
Sound comes as 48 kHz, 16-bit stereo, half a second before it is due on the clock
of `Status.Position` (much less for a live stream); playing it is up to the host.
It is decoded beside libmpv by the FFmpeg libraries that libmpv itself uses, from
MPEG-TS and MP4 only.
Where their versions are not the ones this was checked with, or the sound cannot
be decoded, `OnAudioState` says why, and the picture plays without it.

A stream opened with `ntmediabox.StreamRequest{Live: true}` is **live**: the
worker shows the newest picture it has, not every picture, and after late data it
skips ahead instead of staying behind. It draws at most 30 pictures a second and
takes the rest undrawn. A host that asks for a live stream needs `ntmediabox`
v0.7.0 and a worker built from ntvideo v0.12.0 or newer.

The measurements here and below are from one machine (macOS, Apple silicon) and
are not guarantees. The live picture was about 0.1 to 0.15 s behind (91 to 140 ms),
and the first one came after about 0.2 s. An ordinary stream of the same feed was
about 0.8 s behind. After late data it stayed further behind for good: by what was
held back, and by about a second even when less was held (0.3 s held cost about
1 s).

- `Status.Position` follows the newest picture, so it jumps ahead after late
  data. It counts in the stream's own time stamps and need not start at 0. Use
  how it grows, not its value.
- `Status` never reports `Buffering`. A feed that stops leaves the state at
  `Playing` with a position that stands still, but a position that stands still is
  not always a feed that stops (see 4 below). `Ended` comes after `Stream.End`, as
  for any stream.
- Sound, on macOS only like all stream sound, is released at most 150 ms ahead of
  the position, so the host's sound buffer must be short. With a feed that ffmpeg
  muxed with `-muxdelay 0` it came about 60 ms ahead. A host that waits half a
  second for sound will play it late.
- Sound follows a skip. When more than 500 ms of it is waiting, the older part is
  left out down to the newest 160 ms, and the next chunk is marked
  `Discontinuity`. One late arrival shows as one or two such chunks. While sound
  is being lost as described below, such chunks come all the time, if any sound
  still comes.

A live stream's sound is lost, in part or whole, in five cases. The host is not
told why: `AudioState` still says there is sound. For 1 and 2, the sound of a feed
that ffmpeg muxed with `-muxdelay 0` was written later or earlier by the times
given; unshifted, all of it came.

1. Sound that comes after its picture in the bytes. 50 ms after its picture,
   nearly all of it came (19.05 of 20 s) but with a break about every half second;
   from 100 ms after, none came. With ffmpeg's default MPEG-TS muxing about a
   third to two fifths of the sound came (4.0 of 12 s in one run, 7.9 of 20 s in
   another), with a break about every quarter second. With fragmented MP4 in 1 s
   fragments 0.7 of 12 s came.
2. Sound that runs far ahead of its picture. Up to about 0.5 s ahead all of it
   comes but for the start (at 0.5 s the first 0.4 s was lost); from about 0.6 s
   ahead nearly none does.
3. A picture slower than about 7 a second. The position moves only when a picture
   is shown, so sound is lost between pictures. This follows from the 150 ms above
   and was not measured.
4. A feed whose own time stamps start less than a minute before they wrap, which
   those of MPEG-TS do every 26.5 hours. It reports `Playing` with a position of 0
   and gives no sound until the wrap.
5. A feed too heavy for one processor core. A live stream is decoded on one thread,
   as fast as it arrives. When one core cannot decode the feed in real time, the
   picture falls further and further behind and the sound is lost; a stream that is
   not live copes better with such a feed. 4K at 60 pictures a second and 41 Mbit/s
   kept up (50 ms behind); 4K at 30 pictures a second and 233 Mbit/s did not (4.7 s
   behind after 9 s, and growing).

Nobody has listened to a live stream's sound yet; only its timing was measured.

A stream, live or not, cannot seek, and `Model`, `Player`, and the headless
functions still accept only local files: no address or descriptor can be named as
a source. A live stream is played only through the worker.

Library paths and FFmpeg executable paths must come from trusted host settings.
`PlayerOptions.LibraryPath` selects an explicit libmpv for `Player` or a custom
worker decoder. Worker volume and mute status reflect host preferences; its audio
is always disabled. Hiding a worker-backed widget reduces its render target to
1×1 without resuming playback when shown.

`WithTranscript` renders a link only for http(s) or relative URLs. The example
player strips terminal escape sequences from the source name and error text it
displays, because the browser build takes the source from the page's query
string. The bundled development server binds to the loopback interface only.

## Validation

```sh
go test -race ./...
go vet ./...
CGO_ENABLED=0 go test ./...
GOOS=js GOARCH=wasm go build ./...
cd examples/player && CGO_ENABLED=0 go build .
```

For native playback integration, set `NTVIDEO_TEST_FILE` to a local clip
at least two seconds long with changing image content, then run
`go test -race . -run 'TestMPV|TestPausedInitialFrame|TestKittyPresentation|TestHeadlessMedia' -v`.
Alternatively, `task test-media SOURCE='/absolute/path/to/movie.mp4'` runs those
checks. Run it for each codec/container you want to validate.

On a machine with no audio session (a server over SSH, a container, CI), set
`NTVIDEO_TEST_MPV_AO=null` so libmpv does not probe audio devices, which can
block it there; GitHub Actions does. `NTVIDEO_TEST_MPV_LOG=/path/to/mpv.log`
keeps libmpv's debug log of the most recent player, to see where a hung test
stopped. The sandboxed headless tools refuse a group- or world-writable
executable, so run the tests with `umask 022`: under `umask 002`,
`TestHeadlessSandboxPolicyAndCancellation` fails on the test binary itself.

Browser checks use Node and the installed Chrome browser:

```sh
task dev-deps
task test-web
task test-wasm
task test-browser # builds the site and generates its test clip
```

Validation for v0.12.0: on macOS arm64 (Go 1.27.5, libmpv 0.42.0, FFmpeg 9.1),
`task ci`, `task ci-native`, and `task test-browser` passed, including streamed
playback, a live stream that catches up after late data, the times of a stream's
sound, live and not, and Chrome WASM playback, scrubber and volume controls,
resize, geometry, and cleanup. On Linux arm64 (Go 1.27.4, libmpv 0.37.0), the Go
steps of `task ci` and `task ci-native` passed, including live streams and file
playback in the sandboxed worker; streams have no sound there yet. Linux/amd64,
Windows/amd64, and js/wasm builds passed. Native playback on Linux amd64 is
checked by GitHub Actions. Stall reporting and the bounded wait in `Close` are
covered by unit tests with a fake backend, not by a libmpv that actually hangs.
These automated Kitty checks do not verify a physical terminal display. Native
Windows playback, audible output quality, including a live stream's sound, real
Kitty/tmux display, captions across browsers, and screen-reader behavior have not
been manually verified.

Repository development and validation guidance is in [AGENTS.md](AGENTS.md).
