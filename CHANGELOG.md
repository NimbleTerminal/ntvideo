# CHANGELOG

## Unreleased (2026-12-13)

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
