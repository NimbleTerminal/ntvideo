# Migration guide

## Upgrading to v0.12.0

Existing public API signatures are unchanged, and nothing changes for existing hosts: files and streams that are not live behave as before.

- **To play a live stream, update `ntmediabox` to v0.7.0 in the host and ship the worker built from v0.12.0.** A worker built before v0.12.0 ends the connection when a host calls `Client.OpenStream` with `StreamRequest.Live`.
- A live stream is not an ordinary stream played sooner. `Status.Position` jumps ahead after late data and need not start at 0, `Status` never reports `Buffering`, and sound comes tens of milliseconds before its picture instead of half a second. Read the README on live streams, with its limits on sound, before asking for one.

## Upgrading to v0.11.0

Existing public API signatures are unchanged; `PlayerOptions.StreamAudio` is additive, and a session of `ntmediabox.KindVideo` behaves as before.

- **To get a stream's sound, update `ntmediabox` to v0.6.0 in the host and rebuild the worker with it.** A worker built before v0.11.0 refuses a session of `ntmediabox.KindAV`.

## Upgrading to v0.10.0

Existing public API signatures are unchanged. The worker's decoder additionally implements `ntmediabox.StreamDecoder`.

- **Update `ntmediabox` to v0.5.0 in the host and rebuild the worker with it.** A worker built before v0.10.0 ends the connection when a host calls `Client.OpenStream`. Playing files is unchanged in either direction.

## Upgrading to v0.9.0

Existing public API signatures are unchanged; `ErrBackendStalled` and `WithAudioOutput` are additive. Two behaviors change:

- **Closing waits at most a short grace for a running backend call.** `Close`, `Keep`, `KeepOnMainScreen`, and `Release` still close the backend before they return, and `Release` still returns its close error, unless a backend call is still running after a 250 ms grace. Only then, with a stuck backend such as libmpv blocked in a device call, do they return without it: `Release` returns nil, and the backend closes once that call returns. A host that deletes the media file right after `Release`, for example a temporary copy on Windows, needs to allow for that only when the backend was stuck.
- **A stalled backend is reported.** `Status().State` can now be `Failed` with `ErrBackendStalled`, and later return to playback states if the backend answers. Hosts that treat every `Failed` as final should check for this error. Headless hosts that need no sound can pass `WithAudioOutput(false)` to avoid the audio-device probe that causes most stalls.

## Upgrading to v0.8.0

Upgrade to Go 1.27.0 or newer before building the library or the player example. The new minimum comes from `goffi` v0.6.10.

Existing public API signatures are unchanged; `MediaInfo`, `Cover`, `Waveform`, and `Model.SetPoster` are additive. One behavior changes:

- **A cover is no longer video:** `Probe` reports an attached picture through `MediaInfo.HasCover` and leaves `Width`, `Height`, and `VideoCodec` for real video streams. `FrameAt` and `Frames` therefore return "source has no video" for audio whose only picture is a cover; call `Cover` for it. A video file that carries a cover stays a video.
- **Audio-only playback:** the native libmpv backend no longer draws black frames for a source with no video stream, so a poster set with `WithPoster` or `SetPoster` stays. Such a source never presents a media frame, so `Model.Ready()` stays false; read `Status().State` instead.
- **Browser posters:** a poster from `WithPoster` or `SetPoster` is now shown in browsers too, as the `<video>` element's `poster`; a browser host that passed one only for native builds will see it.
- Rebuild WASM and refresh Booba (`v0.15.0`) and `ntvideo` assets together when upgrading browser hosts.

## Upgrading to v0.7.0

Existing public API signatures are unchanged. Dependency upgrades and new cell-buffer / Sixel / iTerm2 presentation hooks are additive:

- **Remove the Bubble Tea WASM `replace` directive:** `ntvideo`, `ntpicture` (`v0.3.2-0.20261213232530-5f25c959b63e`), and `booba` (`v0.14.0`) now build directly against upstream `charm.land/bubbletea/v2` (`v2.3.0+`), which supports `GOOS=js GOARCH=wasm`. Remove any `replace charm.land/bubbletea/v2 => github.com/neomantra/bubbletea/v2 ...` directive from consuming `go.mod` files, upgrade `nimbleterminal.dev/booba` to `v0.14.0+`, rebuild WASM, and refresh browser assets together (`go tool booba-assets --no-index dist` and `go tool ntvideo-assets dist --force`).
- **Cell-buffer `Draw` and Sixel / iTerm2 `TeaImages`:** `*Model` now implements `uv.Drawable` (`Draw(scr uv.Screen, area uv.Rectangle)`) for direct compositing onto `uv.Screen` and `lipgloss.Canvas` while preserving destination cell backgrounds. Hosts can opt into high-resolution Sixel and iTerm2 playback on terminals without Kitty graphics by passing `WithTeaImages(true)` and appending `v.TeaImages(occluders...)` (or `v.TeaImagesAt(x, y, occluders...)`) to `tea.View.Images`; built-in `CaptionRenderPlain` boxes are clipped out automatically, and `Model.Transport()` reports `"sixel"` or `"iterm2"`. Existing hosts that only call `v.View()` keep Kitty or half-block glyph rendering unchanged. Keep forwarding all Bubble Tea messages (including `tea.ImageSupportMsg`, `uv.PixelSizeEvent`, and `tea.WindowSizeMsg`) to `v.Update`.
- **Confinement updates (`ntmediabox` `v0.3.0` / `ntconfine` `v0.4.0`):** Linux hosts using `WithWorker` or `HeadlessOptions.Sandbox` must rebuild and ship `ntconfine-stage` (`v0.4.0`) alongside the host binary (`ntconfine` `v0.3+` rejects unknown `StageSpec` fields and tightens Linux seccomp/Landlock and macOS Seatbelt enforcement, including automatic macOS host environment hiding).

## Upgrading to v0.6.0

Existing public API signatures are unchanged. New cue-timeline, overlay, caption-mode, and `Player` capabilities are additive:

- Headless and node-graph hosts can parse SRT or WebVTT with `CueAuto` (`ParseCues(r, ntvideo.CueAuto)` / `ParseCueTimeline`), or confine untrusted subtitle parsing out-of-process without `libmpv` via `ParseCuesConfined` / `ParseCueTimelineConfined`, and drive boundary events or random-access lookups with `CueTimeline` (`ActiveAt`) and `CueCursor` (`Observe`, `Seek`, `SetTimeline`, `Active`, `Reset`).
- Embedded or in-memory SRT/WebVTT captions can be supplied via `Caption{Data: bytes, Format: ntvideo.CueAuto}` (at most 4 MiB; mutually exclusive with `Source`). Native staging checks only size and format-flag bounds in the host; worker playback parses staged sidecars exclusively inside the confined helper and reports parse failures via `Status.CaptionCueErr` without stopping playback.
- Hosts rendering custom terminal caption animations over native video can pass `WithCaptionRenderMode(ntvideo.CaptionRenderHost)` to suppress `libmpv` subtitle rasterization without drawing `ntvideo`'s built-in plain caption box, inspect `Model.Ready()` instead of snooping `ntpicture.PresentedMsg`, and composite styled cells safely over Kitty placeholders with `OverlayCells` and `SpliceRows`.
- `PlayerOptions` now accepts `Worker`, `Loop`, `CaptionEvents`, and `SuppressSubtitles`; `Player` adds `LoadSource`, `SelectTrack`, `SetSuppressSubtitles`, `CueTimeline`, and `Step`.
- Rebuild WASM and refresh Booba (`v0.13.0`) and `ntvideo` assets together when upgrading browser hosts.

## Upgrading to v0.5.0

Native hosts can opt into OS-confined out-of-process playback with `WithWorker`
and `ServeWorker` (or `NewWorkerDecoder`), and confine ffprobe/ffmpeg with
`HeadlessOptions.Sandbox` (`*HeadlessSandbox`). Nil `Sandbox` preserves direct
tool execution. A zero `WorkerConfig` or non-nil `HeadlessSandbox` requires OS
confinement; Linux needs `ntconfine-stage` beside the host or an explicit
`StagePath`, and Windows or other platforms without OS enforcement fail closed
unless `AllowUnsandboxed` is set. The confinement perimeter, including what
remains in-process, is [SECURITY.md](SECURITY.md).

Build the `ServeWorker` helper together with the host. With `WithCaptionEvents(true)`,
worker-backed caption events obtain validated cue metadata from a separate
confined helper connection; the host does not parse the subtitle source. Custom
helpers wrapping only `NewWorkerDecoder` with `ntmediabox.Serve` should use
`ServeWorker` to enable that metadata protocol. Metadata errors disable cue
events for that sidecar and report `CaptionCueErr`; video playback continues.
Requests may narrow, but cannot widen, limits configured in the worker's
`PlayerOptions`.

`WithLibraryPath` also selects worker libmpv: its resolved file is readable
inside the sandbox and its path is passed through private staged settings.
Dependencies must be in permitted runtime directories. `PlayerOptions.LibraryPath`
is the equivalent for direct `Player` and custom worker decoders. Worker
mute/volume status follows host preferences, while audio remains disabled.

Browser hosts using Booba must replace `github.com/NimbleMarkets/go-booba`
imports and module requirements with `nimbleterminal.dev/booba` (v0.12.1).
Rebuild WASM and refresh Booba and ntvideo assets together. Custom build scripts
must copy Booba's `serve/static/ntwebterm/` runtime alongside `serve/static/booba/`.
The Bubble Tea WASM replacement below remains required and unchanged. Existing
API signatures are unchanged.

## Upgrading to v0.4.0

Existing APIs are unchanged; `Player` is new and optional. Browser hosts must
update their Bubble Tea WASM replacement to the revision in the
[README](README.md#browser-example), rebuild WASM, and re-export ntvideo and
Booba assets together.

## Upgrading to v0.3.0

Existing method signatures are unchanged from v0.2.0. New caption, headless,
and frame-transform APIs are optional; see the [README](README.md) for examples.

- Native hosts can opt into `WithFrameTransform` and change it on the Tea loop
  with `SetFrameTransform` (nil disables it). Callbacks run off the UI loop and
  must preserve image immutability. Continue driving `Update` to redraw paused
  frames after changes. Browser playback and headless APIs are unaffected.
- Enable `WithCaptionEvents(true)` to receive `CaptionCueMsg` on the Tea loop.
  Keep forwarding every message to `Update` and running its returned command.
  Native cue events support SRT/WebVTT sidecars; embedded subtitle transcripts
  are available separately through headless `Cues`.
- Use `WithNativeCaptionOverlay(true)` for terminal-text captions over video.
  The default remains mpv-rendered captions. The demo's **t** key toggles this.
- `ParseCues` parses SRT/WebVTT without media tools. Container `Cues` and `Frames`
  use ffprobe/ffmpeg independently of libmpv; bitmap subtitles require OCR and
  are not supported by transcript extraction.
- `Frames` defaults to a 640×360 bounding box, at most 16 frames, and a 16 Mi pixel
  output budget. `FrameAt` keeps source dimensions unless output limits are set,
  but shares the output budget; use `MaxFrameWidth`/`MaxFrameHeight` for large media.
- Native hosts can call `Seek` immediately after `Load` to restore a position.
  The latest early seek wins; loading another source discards it. Old samples
  no longer replace status or emit events after seek/load/caption-track changes.
- Browser hosts should rebuild WASM and refresh assets together with
  `go tool ntvideo-assets dist --force`. The exporter now stages complete files
  before publishing; omitting `--force` still preserves existing files.

## Migrating from v0.1.0 to v0.2.0

### Native hosts

- Replace `ntcharts/picture` integration with `nimbleterminal.dev/ntpicture`.
  Share a terminal session and image-ID allocator with other picture widgets
  using `WithTerminalSession` and `WithImageIDAllocator`.
- `Model.Close()` and `Shutdown()` now return `tea.Cmd`. Return
  `tea.Sequence(v.Close(), tea.Quit)` when quitting. `Release() error` tears
  down media only; it does not clean up terminal images. Use `Keep()` or
  `KeepOnMainScreen()` when retaining the final frame.
- Forward every Tea message to `Update` and run its returned command, including
  late messages after closing. Run commands returned by layout, visibility,
  fit, and render-mode setters.
- Remove the `libmpv` build tag and build-time mpv linking requirements. The
  goffi loader supports `CGO_ENABLED=0`; libmpv is required only for playback.
  Debian/Ubuntu needs `libmpv2`, macOS can use Homebrew's `mpv`, and Windows
  needs a trusted libmpv DLL. `WithLibraryPath` accepts a trusted explicit path.
- Playback starts paused with sound enabled. Hiding pauses playback; showing
  does not resume it. The host owns keys. `WithRenderMode`/`SetRenderMode`
  select auto, glyph, or raster output; the example cycles them with **r**.
- `Probe` and `FrameAt` need ffprobe/ffmpeg, independently of libmpv. Native
  media remains local-file-only with configurable size and dimension limits.

### Browser hosts

Update the host's ntvideo dependency and refresh its browser assets together.
Add this declaration to the host's `go.mod`:

```go
tool nimbleterminal.dev/ntvideo/cmd/ntvideo-assets
```

```sh
go tool ntvideo-assets dist --force
```

After initializing Booba, register it before starting WASM:

```js
import {registerBoobaHost} from './ntvideo/surface.js';
const unregister = registerBoobaHost('terminal', booba);
```

Use `WithHost("terminal")` in Go. Call `unregister()` when disposing the terminal.
The canonical bridge is `ntvideoHost`; `ntchartsVideoHost` remains an alias.
Other terminals can supply their own measurement through `registerHost`.

Use `WithNativeControls(false)` when the terminal owns input, and provide
accessible keyboard controls and a description. The optional terminal scrubber
still supports click-and-drag seeking. Keep bounds aligned with the terminal
layout, and hide video when a modal covers it.

Relative and host-created blob URLs work directly. The host must revoke blob
URLs after closing the video or replacing its source; ntvideo does not revoke
them. (From Bubble Tea v2.3.0 and Booba v0.14.0 onward, upstream `charm.land/bubbletea/v2`
supports `js/wasm` directly and no `replace` directive is needed in `go.mod`.)

## Check the migration

Run `task ci`, then `task ci-native` with libmpv and FFmpeg installed.
Use `task test-media SOURCE='/absolute/path/to/video'` for each local format.
For browser changes, run `task dev-deps` and `task test-browser` with Chrome
installed. See the [README validation notes](README.md#validation) for tested
platforms and checks that still need manual verification.
