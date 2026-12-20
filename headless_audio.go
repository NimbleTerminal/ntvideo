package ntvideo

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"strconv"
	"time"
)

// ErrNoCover is returned by Cover for a source without an attached picture.
var ErrNoCover = errors.New("ntvideo: source has no cover picture")

const (
	// maxCoverPixels bounds an attached picture before ffmpeg decodes it:
	// 32 Mi pixels, room for any published artwork size (Apple Music asks
	// for at least 3000x3000) while refusing absurd ones.
	maxCoverPixels = 32 << 20
	// coverEdge is Cover's default output bound on each edge.
	coverEdge          = 2048
	maxWaveformColumns = 4096
	// waveformMaxOutput bounds what ffmpeg may write for a waveform: 2 MiB, or
	// 524288 float32 samples (about 18.2 hours at the minimum rate).
	waveformMaxOutput = maxWaveformColumns * 32 * 4 * 4
	minWaveformRate   = 8
	maxWaveformRate   = 8000
)

// Cover decodes the first attached picture (album art) of an audio or video
// file. It returns ErrNoCover when there is none. A cover of more than 32 Mi
// pixels is an error before it is decoded; Limits do not apply to the source,
// since artwork is commonly larger than a video frame (3000x3000 and up). The
// picture is scaled down, never up, with its aspect kept, to fit
// opts.MaxFrameWidth x MaxFrameHeight, each 2048 when zero, and that output
// size is held to opts.Limits.
func Cover(ctx context.Context, path string, opts HeadlessOptions) (image.Image, error) {
	if opts.MaxFrameWidth < 0 || opts.MaxFrameHeight < 0 {
		return nil, errors.New("ntvideo: cover dimensions must be nonnegative")
	}
	w, h := opts.MaxFrameWidth, opts.MaxFrameHeight
	if w == 0 {
		w = coverEdge
	}
	if h == 0 {
		h = coverEdge
	}
	path, err := validateLocalFile(path, opts.Limits)
	if err != nil {
		return nil, err
	}
	ctx, cancel := opts.deadline(ctx)
	defer cancel()
	info, err := Probe(ctx, path, opts)
	if err != nil {
		return nil, err
	}
	if !info.HasCover {
		return nil, ErrNoCover
	}
	c := info.cover
	if c.width <= 0 || c.height <= 0 {
		return nil, errors.New("ntvideo: cover picture has no size")
	}
	if c.width > maxCoverPixels/c.height {
		return nil, fmt.Errorf("ntvideo: cover picture %dx%d exceeds the 32 Mi pixel limit", c.width, c.height)
	}
	tool := opts.FFmpeg
	if tool == "" {
		tool = "ffmpeg"
	}
	// The box can exceed Limits even when the scaled picture fits. Bound
	// stdout independently, then check the PNG header before allocating pixels.
	limits := opts.Limits.normalized()
	w, h = min(w, maxCoverPixels), min(h, maxCoverPixels)
	pixels := min(int64(min(w, limits.MaxWidth))*int64(min(h, limits.MaxHeight)), limits.MaxPixels, maxCoverPixels)
	data, err := opts.runTool(ctx, path, tool, int(pixels)*8+1<<20,
		"-v", "error", "-nostdin", "-protocol_whitelist", "file", "-threads", "1", "-i", path,
		"-map", "0:"+strconv.Itoa(c.index), "-frames:v", "1", "-an", "-sn", "-dn",
		"-vf", fmt.Sprintf("scale=w='min(iw,%d)':h='min(ih,%d)':force_original_aspect_ratio=decrease", w, h),
		"-c:v", "png", "-f", "image2pipe", "pipe:1")
	if err != nil {
		return nil, err
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("ntvideo: cover picture: %w", err)
	}
	if cfg.Width > w || cfg.Height > h {
		return nil, errors.New("ntvideo: decoded cover exceeds output limits")
	}
	if cfg.Width > limits.MaxWidth || cfg.Height > limits.MaxHeight || int64(cfg.Width)*int64(cfg.Height) > limits.MaxPixels {
		return nil, fmt.Errorf("ntvideo: cover dimensions %dx%d exceed limits", cfg.Width, cfg.Height)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("ntvideo: cover picture: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return img, nil
}

// waveformRate is the sample rate of the loudness envelope for a recording of
// length d: about 32 samples a column, within 8..8000 Hz.
func waveformRate(columns int, d time.Duration) int {
	seconds := d.Seconds()
	if seconds <= 0 {
		return maxWaveformRate
	}
	rate := math.Ceil(float64(columns) * 32 / seconds)
	return int(min(max(rate, minWaveformRate), maxWaveformRate))
}

// Waveform gives the loudness of the first audio stream in columns (1..4096)
// equal slices, each 0..1, the loudest scaled to 1. A silent source gives
// zeros. FFmpeg decodes the entire stream and can exceed the default 15s
// deadline. Increasing opts.Timeout does not raise the 2 MiB envelope cap,
// which holds about 18.2 hours at the minimum rate of 8 Hz.
func Waveform(ctx context.Context, path string, columns int, opts HeadlessOptions) ([]float32, error) {
	if columns < 1 || columns > maxWaveformColumns {
		return nil, fmt.Errorf("ntvideo: waveform columns must be 1..%d", maxWaveformColumns)
	}
	path, err := validateLocalFile(path, opts.Limits)
	if err != nil {
		return nil, err
	}
	ctx, cancel := opts.deadline(ctx)
	defer cancel()
	info, err := Probe(ctx, path, opts)
	if err != nil {
		return nil, err
	}
	if !info.HasAudio {
		return nil, errors.New("ntvideo: source has no audio")
	}
	if info.Duration <= 0 {
		return nil, errors.New("ntvideo: audio has no known duration")
	}
	rate := waveformRate(columns, info.Duration)
	tool := opts.FFmpeg
	if tool == "" {
		tool = "ffmpeg"
	}
	data, err := opts.runTool(ctx, path, tool, waveformMaxOutput,
		"-v", "error", "-nostdin", "-protocol_whitelist", "file", "-threads", "1", "-i", path,
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-af", "aresample=8000,aformat=channel_layouts=mono,aeval=abs(val(0)),aresample="+strconv.Itoa(rate),
		"-f", "f32le", "pipe:1")
	if err != nil {
		return nil, err
	}
	n := len(data) / 4
	levels := make([]float32, columns)
	if n == 0 {
		return levels, nil
	}
	var top float32
	for c := range levels {
		lo := c * n / columns
		hi := max((c+1)*n/columns, lo+1)
		var peak float32
		for i := lo; i < hi && i < n; i++ {
			v := math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
			if v != v || v < 0 || math.IsInf(float64(v), 0) { // NaN, negative, infinite
				continue
			}
			peak = max(peak, v)
		}
		levels[c] = peak
		top = max(top, peak)
	}
	if top > 0 {
		for i := range levels {
			levels[i] = min(levels[i]/top, 1)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return levels, nil
}
