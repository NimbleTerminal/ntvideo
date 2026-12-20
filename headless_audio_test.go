package ntvideo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// audioTools skips the test unless ffmpeg and ffprobe are installed.
func audioTools(t *testing.T) {
	t.Helper()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s not installed", name)
		}
	}
}

func ffmpegRun(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := runMediaTool(ctx, "ffmpeg", 1<<16, append([]string{"-v", "error", "-nostdin", "-y"}, args...)...); err != nil {
		t.Fatal(err)
	}
}

const sine = "sine=frequency=440:duration=3:sample_rate=48000"

func makeCover(t *testing.T, dir string) string {
	t.Helper()
	cover := filepath.Join(dir, "cover.png")
	ffmpegRun(t, "-f", "lavfi", "-i", "color=c=red:s=64x64", "-frames:v", "1", cover)
	return cover
}

func makeToneWithCover(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cover := makeCover(t, dir)
	path := filepath.Join(dir, "tone.m4a")
	ffmpegRun(t, "-f", "lavfi", "-i", sine, "-i", cover, "-map", "0:a", "-map", "1:v", "-ac", "2",
		"-c:a", "aac", "-c:v", "mjpeg", "-disposition:v", "attached_pic", path)
	return path
}

func near3s(d time.Duration) bool {
	return d > 3*time.Second-100*time.Millisecond && d < 3*time.Second+100*time.Millisecond
}

func TestProbeAudioOnly(t *testing.T) {
	audioTools(t)
	path := filepath.Join(t.TempDir(), "tone.m4a")
	ffmpegRun(t, "-f", "lavfi", "-i", sine, "-ac", "2", "-c:a", "aac", path)
	info, err := Probe(context.Background(), path, HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if info.VideoCodec != "" || info.Width != 0 || info.Height != 0 || !info.HasAudio || info.AudioCodec != "aac" ||
		info.SampleRate != 48000 || info.Channels != 2 || info.BitRate <= 0 || info.HasCover || !near3s(info.Duration) {
		t.Fatalf("%+v", info)
	}
}

func TestProbeCoverIsNotVideo(t *testing.T) {
	audioTools(t)
	info, err := Probe(context.Background(), makeToneWithCover(t), HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasCover || info.VideoCodec != "" || info.Width != 0 || info.Height != 0 || !info.HasAudio || !near3s(info.Duration) {
		t.Fatalf("%+v", info)
	}
}

func TestProbeOversizedCover(t *testing.T) {
	audioTools(t)
	info, err := Probe(context.Background(), makeToneWithCover(t), HeadlessOptions{Limits: Limits{MaxWidth: 32, MaxHeight: 32}})
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasCover || !info.HasAudio {
		t.Fatalf("%+v", info)
	}
}

func TestProbeTags(t *testing.T) {
	audioTools(t)
	want := Tags{"T", "A", "B", "3", "2026", "G"}
	meta := []string{"-metadata", "title=T", "-metadata", "artist=A", "-metadata", "album=B", "-metadata", "track=3", "-metadata", "date=2026", "-metadata", "genre=G"}
	for _, c := range []struct{ name, codec string }{{"t.flac", "flac"}, {"t.opus", "libopus"}} {
		path := filepath.Join(t.TempDir(), c.name)
		ffmpegRun(t, append([]string{"-f", "lavfi", "-i", sine, "-c:a", c.codec}, append(meta, path)...)...)
		info, err := Probe(context.Background(), path, HeadlessOptions{})
		if err != nil {
			t.Fatal(c.name, err)
		}
		if info.Tags != want {
			t.Fatalf("%s: %+v", c.name, info.Tags)
		}
	}
}

func TestProbeTagsArePlain(t *testing.T) {
	audioTools(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "t.flac")
	ffmpegRun(t, "-f", "lavfi", "-i", sine, "-c:a", "flac", "-metadata", "title=a\x1b[31mb\u202ec", "-metadata", "artist="+strings.Repeat("é", 1000), path)
	info, err := Probe(context.Background(), path, HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(info.Tags.Title, '\x1b') || strings.ContainsRune(info.Tags.Title, '\u202e') || !strings.Contains(info.Tags.Title, "b") {
		t.Fatalf("%q", info.Tags.Title)
	}
	if n := len([]rune(info.Tags.Artist)); n != 256 {
		t.Fatalf("artist has %d runes", n)
	}
}

func TestProbeVideoStaysVideo(t *testing.T) {
	audioTools(t)
	path := filepath.Join(t.TempDir(), "clip.mp4")
	ffmpegRun(t, "-f", "lavfi", "-i", "testsrc=duration=1:size=64x48:rate=10", "-f", "lavfi", "-i", "sine=duration=1", "-c:v", "mpeg4", "-c:a", "aac", "-shortest", path)
	info, err := Probe(context.Background(), path, HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if info.VideoCodec != "mpeg4" || info.Width != 64 || info.Height != 48 || info.HasCover || !info.HasAudio || info.Duration <= 0 {
		t.Fatalf("%+v", info)
	}
}

func TestCover(t *testing.T) {
	audioTools(t)
	img, err := Cover(context.Background(), makeToneWithCover(t), HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 64 || b.Dy() != 64 {
		t.Fatalf("cover is %v", b)
	}
	if r, g, b, _ := img.At(32, 32).RGBA(); r>>8 < 200 || g>>8 > 60 || b>>8 > 60 {
		t.Fatalf("cover is not red: %d %d %d", r>>8, g>>8, b>>8)
	}

	plain := filepath.Join(t.TempDir(), "tone.m4a")
	ffmpegRun(t, "-f", "lavfi", "-i", sine, "-c:a", "aac", plain)
	if _, err := Cover(context.Background(), plain, HeadlessOptions{}); !errors.Is(err, ErrNoCover) {
		t.Fatalf("plain tone: %v", err)
	}

	path := makeToneWithCover(t)
	for _, limits := range []Limits{{MaxWidth: 32, MaxHeight: 32}, {MaxPixels: 4095}} {
		if _, err := Cover(t.Context(), path, HeadlessOptions{Limits: limits}); err == nil || !strings.Contains(err.Error(), "cover dimensions 64x64") {
			t.Fatalf("limits %+v: %v", limits, err)
		}
	}
}

// makeHalfSilent makes a 2 s file: 1 s of silence, then 1 s of full-scale sine.
func makeHalfSilent(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "half.wav")
	ffmpegRun(t, "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=1", "-f", "lavfi", "-i", "sine=frequency=440:duration=1:sample_rate=8000",
		"-filter_complex", "[0][1]concat=n=2:v=0:a=1,volume=1.0", "-c:a", "pcm_s16le", path)
	return path
}

func TestWaveform(t *testing.T) {
	audioTools(t)
	levels, err := Waveform(context.Background(), makeHalfSilent(t), 100, HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(levels) != 100 {
		t.Fatalf("%d columns", len(levels))
	}
	var top float32
	for i, v := range levels {
		if i <= 44 && v >= 0.05 {
			t.Fatalf("column %d is %v, want silence", i, v)
		}
		if i >= 55 && v <= 0.5 {
			t.Fatalf("column %d is %v, want loud", i, v)
		}
		top = max(top, v)
	}
	if top != 1 {
		t.Fatalf("loudest is %v", top)
	}
}

func TestWaveformSilence(t *testing.T) {
	audioTools(t)
	path := filepath.Join(t.TempDir(), "quiet.wav")
	ffmpegRun(t, "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=1", "-c:a", "pcm_s16le", path)
	levels, err := Waveform(context.Background(), path, 100, HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(levels) != 100 {
		t.Fatalf("%d columns", len(levels))
	}
	for i, v := range levels {
		if v != 0 {
			t.Fatalf("column %d is %v", i, v)
		}
	}
}

func TestWaveformColumns(t *testing.T) {
	// A missing tool proves none is launched: the columns are refused first.
	opts := HeadlessOptions{FFmpeg: "/nonexistent/ffmpeg", FFprobe: "/nonexistent/ffprobe"}
	for _, n := range []int{0, -1, 4097} {
		_, err := Waveform(context.Background(), filepath.Join(t.TempDir(), "x.wav"), n, opts)
		if err == nil || !strings.Contains(err.Error(), "columns") {
			t.Fatalf("columns %d: %v", n, err)
		}
	}
}

func TestWaveformRateBounded(t *testing.T) {
	for _, c := range []struct {
		columns int
		d       time.Duration
	}{{1024, 10 * time.Hour}, {4096, 2 * time.Second}, {1, time.Millisecond}, {1024, 3 * time.Minute}} {
		rate := waveformRate(c.columns, c.d)
		if rate < 8 || rate > 8000 {
			t.Fatalf("%d columns, %v: rate %d", c.columns, c.d, rate)
		}
		if bytes := float64(rate) * c.d.Seconds() * 4; bytes > waveformMaxOutput {
			t.Fatalf("%d columns, %v: %v bytes exceed %d", c.columns, c.d, bytes, waveformMaxOutput)
		}
	}
	if got := waveformRate(1024, 60*time.Second); got != 547 { // ceil(1024*32/60)
		t.Fatalf("rate %d", got)
	}
}

func TestWaveformNoAudio(t *testing.T) {
	audioTools(t)
	path := filepath.Join(t.TempDir(), "silent.mp4")
	ffmpegRun(t, "-f", "lavfi", "-i", "testsrc=duration=1:size=64x48:rate=10", "-c:v", "mpeg4", path)
	if _, err := Waveform(context.Background(), path, 100, HeadlessOptions{}); err == nil {
		t.Fatal("a file with no audio gave a waveform")
	}
}

func TestFramesSkipLeadingCover(t *testing.T) {
	audioTools(t)
	if runtime.GOOS == "windows" {
		t.Skip("probe fixture requires a POSIX shell")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "clip.mkv")
	// Muxers can reorder attached pictures. Supply a fixed probe result for
	// two real streams so the cover reliably precedes the video.
	ffmpegRun(t, "-f", "lavfi", "-i", "color=red:s=64x64:d=1",
		"-f", "lavfi", "-i", "color=blue:s=64x48:d=1",
		"-map", "0:v", "-map", "1:v", "-c:v", "mpeg4", path)
	probe := filepath.Join(dir, "probe")
	const script = `#!/bin/sh
echo '{"streams":[
{"index":0,"codec_type":"video","width":64,"height":64,"disposition":{"attached_pic":1}},
{"index":1,"codec_type":"video","codec_name":"mpeg4","width":64,"height":48}]}'
`
	if err := os.WriteFile(probe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	opts := HeadlessOptions{FFprobe: probe}
	single, err := FrameAt(t.Context(), path, 0, opts)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := Frames(t.Context(), path, []time.Duration{time.Second / 2, 0}, opts)
	if err != nil {
		t.Fatal(err)
	}
	for i, img := range append(batch, single) {
		if got := img.Bounds().Dy(); got != 48 {
			t.Fatalf("frame %d height = %d, want 48", i, got)
		}
	}
}

// makeToneWithSizedCover attaches a w×h PNG cover (lossless, so nothing rounds
// the size) to a short tone.
func makeToneWithSizedCover(t *testing.T, w, h int) string {
	t.Helper()
	dir := t.TempDir()
	cover := filepath.Join(dir, "cover.png")
	ffmpegRun(t, "-f", "lavfi", "-i", fmt.Sprintf("color=c=blue:s=%dx%d", w, h), "-frames:v", "1", cover)
	path := filepath.Join(dir, "tone.m4a")
	ffmpegRun(t, "-f", "lavfi", "-i", "sine=frequency=440:duration=1:sample_rate=8000", "-i", cover,
		"-map", "0:a", "-map", "1:v", "-c:a", "aac", "-c:v", "png", "-disposition:v", "attached_pic", path)
	return path
}

func TestCoverScalesLargeArtwork(t *testing.T) {
	audioTools(t)
	// Apple Music's minimum artwork size is over the frame MaxPixels default.
	img, err := Cover(context.Background(), makeToneWithSizedCover(t, 3000, 3000), HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 2048 || b.Dy() != 2048 {
		t.Fatalf("3000x3000 cover gave %v, want 2048x2048", b)
	}
	img, err = Cover(context.Background(), makeToneWithSizedCover(t, 3000, 1500), HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 2048 || b.Dy() != 1024 {
		t.Fatalf("3000x1500 cover gave %v, want 2048x1024", b)
	}
}

func TestCoverRefusesHugeArtwork(t *testing.T) {
	audioTools(t)
	// 6000x6000 is 36 MP, over the 32 Mi pixel cover bound.
	_, err := Cover(context.Background(), makeToneWithSizedCover(t, 6000, 6000), HeadlessOptions{})
	if err == nil || !strings.Contains(err.Error(), "32 Mi pixel") {
		t.Fatalf("36 MP cover: %v", err)
	}
}

func TestCoverDoesNotUpscale(t *testing.T) {
	audioTools(t)
	img, err := Cover(context.Background(), makeToneWithSizedCover(t, 64, 64), HeadlessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 64 || b.Dy() != 64 {
		t.Fatalf("64x64 cover gave %v", b)
	}
}

func TestCoverHonoursMaxFrameSize(t *testing.T) {
	audioTools(t)
	path := makeToneWithSizedCover(t, 1200, 600)
	for _, c := range []struct{ mw, mh, w, h int }{{300, 0, 300, 150}, {0, 100, 200, 100}, {400, 100, 200, 100}} {
		img, err := Cover(context.Background(), path, HeadlessOptions{
			MaxFrameWidth: c.mw, MaxFrameHeight: c.mh,
			Limits: Limits{MaxWidth: c.w, MaxHeight: c.h, MaxPixels: int64(c.w * c.h)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if b := img.Bounds(); b.Dx() != c.w || b.Dy() != c.h {
			t.Fatalf("max %dx%d gave %v, want %dx%d", c.mw, c.mh, b, c.w, c.h)
		}
	}
	if _, err := Cover(context.Background(), path, HeadlessOptions{MaxFrameWidth: -1}); err == nil {
		t.Fatal("negative frame size accepted")
	}
}

func TestCoverFormatsWithHDLimits(t *testing.T) {
	audioTools(t)
	dir := t.TempDir()
	cover := makeCover(t, dir)
	for _, ext := range []string{"mp3", "flac", "mka", "mkv"} {
		t.Run(ext, func(t *testing.T) {
			path := filepath.Join(dir, "tone."+ext)
			args := []string{"-f", "lavfi", "-i", sine}
			switch ext {
			case "mka", "mkv":
				if ext == "mkv" {
					args = append(args, "-f", "lavfi", "-i", "color=blue:s=64x48:d=1", "-c:v", "mpeg4")
				}
				args = append(args, "-c:a", "flac", "-attach", cover, "-metadata:s:t", "mimetype=image/png")
			default:
				args = append(args, "-i", cover, "-map", "0:a", "-map", "1:v", "-c:v", "copy", "-disposition:v", "attached_pic")
			}
			ffmpegRun(t, append(args, path)...)
			opts := HeadlessOptions{Limits: Limits{MaxWidth: 1920, MaxHeight: 1080, MaxPixels: 1920 * 1080}}
			img, err := Cover(t.Context(), path, opts)
			if err != nil {
				t.Fatal(err)
			}
			if b := img.Bounds(); b.Dx() != 64 || b.Dy() != 64 {
				t.Fatalf("cover bounds %v", b)
			}
			if ext == "mkv" {
				frame, err := FrameAt(t.Context(), path, 0, opts)
				if err != nil {
					t.Fatal(err)
				}
				if b := frame.Bounds(); b.Dx() != 64 || b.Dy() != 48 {
					t.Fatalf("video bounds %v", b)
				}
			}
		})
	}
}

func TestWaveformOutputBoundary(t *testing.T) {
	const capacity = 65536 * time.Second
	for _, d := range []time.Duration{capacity, capacity + time.Second} {
		rate := waveformRate(maxWaveformColumns, d)
		bytes := int64(d/time.Second) * int64(rate) * 4
		if rate != 8 || (bytes > waveformMaxOutput) != (d > capacity) {
			t.Fatalf("%v at %d Hz produces %d bytes, limit %d", d, rate, bytes, waveformMaxOutput)
		}
	}
}
