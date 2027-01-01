# CHANGELOG

## v0.12.1 (2027-01-01)

 * **Dependencies:**
   * Update `ntmediabox` to v0.8.0, `ntpicture` to v0.4.0, and Bubble Tea to v2.4.2. The example player also moves to Booba v0.16.1.

## v0.12.0 (2026-12-27)

 * **The worker keeps a live stream at now:**
   * A stream opened with `ntmediabox.StreamRequest{Live: true}` shows the newest picture and skips ahead after late data. `Status.Position` follows that picture and counts in the stream's own time stamps, and `Status` never reports `Buffering`. Streams that are not live behave as before.
   * A live stream's sound (macOS) is released at most 150 ms ahead of the position, so the host's sound buffer must be short. After a skip the older sound is left out and the next chunk is marked `Discontinuity`.
   * Live sound that comes after its picture in the bytes has breaks, and from about 100 ms after it none comes. Up to about 0.5 s ahead of its picture all of it comes but for the start, and from about 0.6 s ahead nearly none does. A picture slower than about 7 a second loses sound too; that follows from the 150 ms and was not measured. The host is not told why: `AudioState` still says there is sound. The README has the measurements and the other limits of live streams.
 * **Dependencies:**
   * Update `ntmediabox` to v0.7.0.

## v0.11.0 (2026-12-26)

 * **The worker can give a stream's sound to its host (macOS):**
   * `ServeWorker` accepts `ntmediabox.KindAV` sessions, and `PlayerOptions.StreamAudio` asks `NewWorkerDecoder` for the same. The host gets 48 kHz stereo samples with their times on the clock of `Status.Position`, half a second early. The worker still opens no audio device.
   * Sound is decoded beside libmpv, by the FFmpeg libraries that libmpv uses. The picture never waits for it. An FFmpeg whose major versions were not checked, or sound that cannot be decoded, gives a reason instead of sound.
 * **Dependencies:**
   * Update `ntmediabox` to v0.6.0.

## v0.10.0 (2026-12-23)

 * **The worker plays bytes as they arrive:**
   * `ServeWorker` and `NewWorkerDecoder` accept `ntmediabox.Client.OpenStream` on macOS and Linux. A host that fetches live or segmented media itself can play it without staging a file. libmpv reads the bytes from a pipe that the worker owns, so its sandbox and source restrictions are unchanged.
   * Read-ahead is limited to 32 MiB or 30 seconds, and played media is dropped, so a stream of any length uses bounded memory. Picture limits apply as they do to files.
   * `Model`, `Player`, and the headless functions still accept only local files.
 * **Dependencies:**
   * Update `ntmediabox` to v0.5.0.

## v0.9.0 (2026-12-20)

 * **A stuck media backend no longer freezes the host:**
   * `Model.Close`, `Keep`, `KeepOnMainScreen`, and `Release` wait at most a short grace (250 ms) for a backend call that is still running. A libmpv blocked in a device or driver call used to hang the host's event loop when it quit. A healthy call finishes within the grace, so the backend is closed before they return and `Release` reports its close error, as before; only a backend still busy after the grace is closed later, once its call returns, and then `Release` returns nil.
   * Add `ErrBackendStalled`. A sample that has not returned after five seconds sets `Status().State` to `Failed` with this error and sends an `EventMsg`; the Model recovers by itself if the backend answers later.
   * Add `WithAudioOutput(enabled bool)`. `WithAudioOutput(false)` plays through libmpv's null audio output, so no audio device is opened; audio is still decoded and timed. On Linux, probing PipeWire where no audio session runs (over SSH, in containers, in CI) could block libmpv.
 * **CI:**
   * Run libmpv tests with the null audio output (`NTVIDEO_TEST_MPV_AO`) and print libmpv's log (`NTVIDEO_TEST_MPV_LOG`) after a failure. The native jobs had hung intermittently since v0.4.0 while probing PipeWire on a runner with no sound card.
   * Fix the browser test's intermittent timeout waiting for the file chooser opened with the `o` key. Playwright intercepts choosers only while a `filechooser` listener exists, so the test keeps one for its whole run; it also prints Chrome's warnings and file-input clicks if it fails.

## v0.8.0 (2026-12-19)

 * **Audio files: covers, details, and tags in `Probe`:**
   * `MediaInfo` adds `HasCover` (an attached picture, disposition `attached_pic`), `SampleRate`, `Channels`, `BitRate` (the first audio stream's, else the format's), and `Tags` (`Title`, `Artist`, `Album`, `Track`, `Date`, `Genre`), each plain text of at most 256 runes with escapes and bidirectional controls removed.
   * An attached cover is a picture, not video: it no longer sets `Width`, `Height`, or `VideoCodec`, and its stream duration no longer inflates `Duration`.
   * **Behavior change:** `FrameAt` and `Frames` now return "source has no video" for audio whose only picture is a cover. Use `Cover` to get that picture.
 * **`Cover` and `Waveform`:**
   * Add `Cover(ctx, path, opts)`, which decodes the first attached picture (album art) of an audio or video file and returns the new `ErrNoCover` when there is none. A cover over 32 Mi pixels is an error before it is decoded, while `Probe` still succeeds with `HasCover` set; larger artwork than a video frame (3000×3000 and up) is scaled down by ffmpeg, never up, to fit `MaxFrameWidth`×`MaxFrameHeight` (2048 each by default), and `HeadlessOptions.Limits` apply to the actual scaled dimensions.
   * Add `Waveform(ctx, path, columns, opts)`, which gives the loudness of the first audio stream in 1..4096 equal slices, each 0..1 with the loudest scaled to 1 (a silent source gives zeros). Full-stream decoding can exceed the default 15-second deadline. The 2 MiB envelope cap holds about 18.2 hours at 8 Hz.
 * **`SetPoster` and audio-only sources:**
   * Add `Model.SetPoster`, which replaces the picture shown until the first video frame is submitted, so a host can show a cheap poster first and a better one (a cover, a waveform) when it is ready. Once a frame is pending or displayed, it only records the image. Loading a new source shows the recorded poster again (or clears the picture when there is none), so the previous video's last frame never stays on screen while audio plays; call `SetPoster` after `Load` when the new source has different art. A seek no longer cancels a poster that has not been presented yet.
   * Show the poster in browsers: `WithPoster` and `SetPoster` set the `<video>` element's `poster` to a PNG `blob:` URL (scaled to fit 2048×2048, revoked when replaced or on `Close`), which the browser keeps on screen while an audio-only source plays instead of a black box.
   * Fix the libmpv backend drawing black frames for a source with no video stream (music, or a cover that is not displayed), which replaced the host's poster. `Frame` now returns nothing unless the loaded source has a video stream, so a native audio-only source never presents a media frame and `Model.Ready()` stays false; hosts read `Status().State` for audio.
 * **Browser demo:**
   * Add a local file picker and drag-and-drop to the browser WASM demo.
 * **Dependencies:**
   * Update `ntpicture` to v0.3.2, Bubble Tea to v2.4.1, `ultraviolet` to v0.0.0-20261216112014-4a8c41abade1, `x/ansi` to v0.12.1, `ntmediabox` to v0.4.0, and the browser example's `booba` to v0.15.0. Updating `goffi` to v0.6.10 raises the minimum Go version to 1.27.0 for both modules. Existing public API signatures are unchanged.

## v0.7.0 (2026-12-13)

 * **Upstream Bubble Tea v2.3.0 and Booba v0.14.0:**
   * Build directly against upstream `charm.land/bubbletea/v2` v2.3.0 (`GOOS=js GOARCH=wasm` supported upstream) and drop the `neomantra/bubbletea/v2` `replace` directive from both modules.
   * Upgrade `examples/player` to `nimbleterminal.dev/booba` v0.14.0, switch `examples/player` and `cmd/ntvideo-assets` argument parsing to `github.com/spf13/pflag` (preserving legacy single-dash options), export browser runtime assets and notices via `go tool booba-assets --no-index`, and support `?renderer=` URL selection in the browser demo.
 * **`uv.Drawable` compositing and Sixel / iTerm2 `tea.View.Images` support:**
   * Implement `uv.Drawable` (`Model.Draw`) on `*Model` for direct compositing onto `uv.Screen` and `lipgloss.Canvas` while preserving underlying cell background colors across Kitty placeholders, glyphs, Sixel/iTerm2 footprints, plain captions, placeholders, and the scrubber row.
   * Add opt-in `WithTeaImages`, `Model.TeaImages`, and `Model.TeaImagesAt` (backed by `ntpicture` v0.3.2-0.20261213232530-5f25c959b63e) for high-resolution Sixel and iTerm2 playback via `tea.View.Images` when Kitty graphics are unavailable, with automatic `CaptionRenderPlain` cutouts, `sixel`/`iterm2` reporting in `Model.Transport()`, and `--render kitty|sixel|iterm2` protocol overrides in `examples/player`.
 * **Dependencies and confinement (`ntmediabox` v0.3.0 / `ntconfine` v0.4.0):**
   * Update `ntpicture` to v0.3.2-0.20261213232530-5f25c959b63e, `ntmediabox` to v0.3.0, `ntconfine` to v0.4.0, `x/ansi` to v0.12.0, `ultraviolet`, `go-runewidth` to v0.0.33, `golang.org/x/image` to v0.49.0, and `golang.org/x/sys` to v0.51.0. Existing public API signatures are unchanged.
   * Drain late worker stderr via `ntconfine.Helper.Wait` when a confined worker connection closes with initially empty stderr diagnostics, and preserve `Dir` and `WaitDelay` from `ntmediabox.Command` in confined headless tool execution.

## v0.6.0 (2026-11-15)

 * **Subtitle timeline, cursor, auto-detection, and confined parsing:**
   * Export `CueTimeline` (`NewCueTimeline`, `ParseCueTimeline`, `Len`, `Cues`, `ActiveAt`) and `CueCursor` (`NewCueCursor`, `Observe`, `Seek`, `SetTimeline`, `Active`, `Reset`) so headless and node-graph hosts share `Model`'s exact cue boundary, overlap, seek, track-change, and loop-wrap semantics, with terminal-safe plain-text sanitization and bounded cue/byte caps enforced by construction.
   * Add `CueAuto` and zero-copy `DetectCueFormat` to `ParseCues`, plus `ParseCuesConfined` and `ParseCueTimelineConfined` to parse untrusted SRT/WebVTT streams out-of-process in a short-lived OS-confined `ntmediabox` `ServeWorker` helper without loading `libmpv` or parsing subtitle contents in the host.
   * Add `Caption.Data` and `Caption.Format` for bounded (`<= 4 MiB`) inline SRT/WebVTT sidecars without caller-managed temporary files. Native staging checks only transport bounds in the host; `WithWorker` / `PlayerOptions.Worker` parses staged sidecars exclusively inside the confined helper and surfaces parse failures on `Status.CaptionCueErr` without stopping video playback.
 * **Host-owned terminal overlays and readiness:**
   * Add `CaptionRenderMode` (`CaptionRenderBackend`, `CaptionRenderPlain`, `CaptionRenderHost`), `WithCaptionRenderMode`, `Model.SetCaptionRenderMode`, and `Model.Ready()` so hosts rendering custom caption animations can suppress `libmpv` burned-in subtitles without drawing `ntvideo`'s plain box or snooping `ntpicture.PresentedMsg`.
   * Export Kitty-placeholder-safe terminal compositors `OverlayCell`, `OverlayCells`, and `SpliceRows` backed by single-pass per-row `ultraviolet` cell parsing, stripping ANSI escapes, control runes, and bidirectional overrides while preserving adjacent Kitty `\U0010eeee` placeholders and avoiding SGR growth.
 * **Headless `Player` parity and native backend improvements:**
   * Expand `PlayerOptions` with `Worker` (`*WorkerConfig` for confined `ntmediabox` decoding), `Loop`, `CaptionEvents`, and `SuppressSubtitles`, and add `Player.LoadSource`, `SelectTrack`, `SetSuppressSubtitles`, `CueTimeline`, and single-frame `Step` (`frame-step` on in-process `libmpv`).
   * Return `*image.RGBA` directly from `libmpv` software rendering, wake the render loop immediately on load/seek/resize/step, populate `Status.Width`, `Status.Height`, and `Status.FPS` when reported by the backend, and fix `TestPlayerRealPlayback` (`task test-media` now runs `TestPlayer*`).
 * **Dependencies:**
   * Update `ntpicture` to v0.2.0, `ntmediabox` / `ntconfine` to v0.2.0, and the browser example's `booba` dependency to v0.13.0. Existing public API signatures are unchanged.

## v0.5.1 (2026-11-05)

 * Fix confined playback on macOS when LibreSSL needs its system OpenSSL configuration; grant read access to that file only.
 * Include bounded, control-stripped worker stderr in protocol connection failures so startup errors are actionable.

## v0.5.0 (2026-11-05)

 * Add opt-in `WithWorker`, `ServeWorker`, and `NewWorkerDecoder` for OS-confined out-of-process playback and caption-cue metadata through `nimbleterminal.dev/ntmediabox` v0.1.0 and `nimbleterminal.dev/ntconfine` v0.1.1.
 * Add opt-in `HeadlessOptions.Sandbox` confinement through ntmediabox for ffprobe/ffmpeg, preserving deadlines, output bounds, and sparse frame extraction, and fix a subprocess output-limit bypass through `bytes.Buffer.ReadFrom`.
 * Forward trusted `WithLibraryPath` settings to confined workers with a literal library-file read grant; add `PlayerOptions.LibraryPath`.
 * Document the in-process, worker, and headless security perimeter in `SECURITY.md`.
 * Migrate the browser player to `nimbleterminal.dev/booba` v0.12.1 and copy its ntwebterm runtime assets. Rebuild WASM and re-export browser assets together.
 * Update ntpicture to v0.1.5, goffi to v0.6.8, and terminfo to v1.3.1. Public API signatures are unchanged.

## v0.4.0 (2026-11-01)

 * Add `Player`: native playback for hosts that present frames themselves, with no terminal or Bubble Tea.
 * Add `PlayerOptions` to disable hardware decoding and audio, and to set `Limits`.
 * Update Go dependencies, including ntpicture v0.1.4, Bubble Tea v2.1.1, and Booba v0.10.7.
 * Use ntpicture's dirty-frame updates on terminals that report support.
 * Refresh the browser build's Booba assets. Rebuild WASM and re-export assets together.

## v0.3.0 (2026-10-22)

 * Add optional native `FrameTransform` processing with `WithFrameTransform` and `SetFrameTransform`, including paused redraws and cancellation of stale presentation work.
 * Add caption controls, native terminal-text overlays, and opt-in timestamped cue enter/exit events.
 * Export bounded SRT/WebVTT parsing and headless subtitle transcripts with `ParseCues` and `Cues`; expose subtitle languages, titles, and dispositions in `Probe`.
 * Add size-limited `Frames` batches using one FFmpeg process and sparse seeks. `FrameAt` also accepts output-size limits.
 * Hold native seeks until loading finishes, so hosts can restore positions immediately after `Load`.
 * Discard stale playback samples, give status events independent track slices, and reject invalid timestamps.
 * Report libmpv ABI call failures as errors and publish browser assets only after complete writes.

## v0.2.0 (2026-10-21)

 * Migrate to `ntpicture` with shared terminal sessions and image IDs; update dependencies, including Booba. **API change:** `Model.Close` now returns `tea.Cmd`; use `Release` for media-only teardown.
 * Load libmpv at runtime through goffi, enabling pure-Go builds without mpv development headers. Report an installation hint when libmpv is missing.
 * Add headless `Probe` and `FrameAt`, local-file validation, configurable media limits, and pause-on-hide.
 * Add auto, glyph, and raster rendering modes with the player's **r** toggle; wait for terminal capability detection before switching to raster.
 * Add `registerBoobaHost`, `WithNativeControls(false)`, and browser asset export through `go tool ntvideo-assets DIR [--force]`.
 * Expand browser lifecycle and native playback tests, including H.264 and Ogg validation on Linux ARM64.

## v0.1.0 (2026-10-09)

 * feat(video): Initial release of `ntvideo`, a Bubble Tea v2 video widget. `ntvideo.Model` queues `Play`, `Pause`, `Seek`, `Load`, volume, mute, and track selection on the Tea loop; `Status` and `EventMsg` report state. Browsers (`js/wasm`) play through an HTML video element positioned over the terminal; native builds with `-tags libmpv` play through libmpv and present frames with `ntcharts/picture` as Kitty graphics or half-blocks; other builds report `ErrUnsupported`.
 * feat(video): `FitContain`, `FitCover`, and `FitFill`, `WithScrubber`, captions and audio-track selection, `WithPoster`, and a browser transcript link.
 * feat(video): Native Kitty frames use shared memory by default and fall back to direct PNG when the terminal lacks support. `WithKittyMedium` selects the transport; `Model.Transport()` reports it.
 * feat(examples): `examples/player`, a native and browser player with keyboard and mouse controls, hosted at https://nimbleterminal.github.io/ntvideo/.
 * feat(ci): GitHub Actions for portable, libmpv, and Chrome checks, and a Pages deployment of the browser demo.
