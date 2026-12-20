package ntvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// MediaInfo is independent of a terminal and does not require libmpv.
type MediaInfo struct {
	Duration               time.Duration
	Width, Height          int
	VideoCodec, AudioCodec string
	HasAudio               bool
	HasCover               bool  // an attached picture (disposition attached_pic)
	SampleRate, Channels   int   // the first audio stream's
	BitRate                int64 // bits/s: the first audio stream's, else the format's
	Tags                   Tags
	Subtitles              []SubtitleStream

	videoIndex int         // absolute stream index matching Width and Height
	cover      coverStream // the first attached picture, for Cover
}

// coverStream locates an attached picture: its container stream index and size.
type coverStream struct{ index, width, height int }

// Tags are the descriptive tags of an audio or video file, each plain text of
// at most 256 runes (no escapes or bidirectional controls).
type Tags struct{ Title, Artist, Album, Track, Date, Genre string }

// SubtitleStream describes a container stream. Index is its subtitle-only
// ordinal (0:s:N); StreamIndex is its absolute container stream index.
type SubtitleStream struct {
	Index, StreamIndex     int
	Codec, Language, Title string
	Default, Forced        bool
}

// HeadlessOptions selects trusted tool executables and resource limits. Empty
// paths use ffprobe/ffmpeg from PATH. Each operation has a default 15s deadline.
type HeadlessOptions struct {
	Limits          Limits
	FFprobe, FFmpeg string
	Timeout         time.Duration
	// Sandbox confines ffprobe/ffmpeg with ntmediabox when non-nil. The zero
	// configuration requires OS enforcement; nil preserves direct execution.
	Sandbox *HeadlessSandbox
	// SubtitleStream selects the zero-based subtitle ordinal for Cues.
	SubtitleStream int
	// MaxFrameWidth/Height bound output images, preserving aspect ratio.
	// Frames defaults to 640x360; FrameAt retains source size when both are zero;
	// Cover uses 2048 for either that is zero.
	MaxFrameWidth, MaxFrameHeight int
}

// HeadlessSandbox configures OS confinement for headless media tools. Read
// access is limited to the input file and runtime libraries, with no writable
// paths or network access. SRT/WebVTT sidecars are still parsed in the host.
type HeadlessSandbox struct {
	// StagePath selects ntconfine-stage on Linux; empty resolves it beside
	// the host executable. macOS uses sandbox-exec without a stage binary.
	StagePath string
	// AllowUnsandboxed explicitly permits fallback when enforcement is unavailable.
	AllowUnsandboxed bool
}

func (o HeadlessOptions) deadline(ctx context.Context) (context.Context, context.CancelFunc) {
	d := o.Timeout
	if d <= 0 {
		d = 15 * time.Second
	}
	return context.WithTimeout(ctx, d)
}

// boundedBuffer stops a subprocess whose output exceeds the expected budget.
type boundedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.max-b.buf.Len() {
		return 0, errors.New("ntvideo: tool output exceeds limit")
	}
	return b.buf.Write(p)
}

func (b *boundedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *boundedBuffer) String() string { return b.buf.String() }
func runMediaTool(ctx context.Context, name string, maxOutput int, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return collectMediaTool(ctx, name, cmd, maxOutput)
}

func collectMediaTool(ctx context.Context, name string, cmd *exec.Cmd, maxOutput int) ([]byte, error) {
	out := &boundedBuffer{max: maxOutput}
	stderr := &boundedBuffer{max: 64 << 10}
	cmd.Stdout = out
	cmd.Stderr = stderr
	// Bound pipe cleanup even when an external tool leaves descendants behind.
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("ntvideo: %s: %w: %s", name, err, stderr.String())
	}
	return out.Bytes(), nil
}

// Probe reads local metadata with ffprobe, with network protocols disabled.
func Probe(ctx context.Context, path string, opts HeadlessOptions) (MediaInfo, error) {
	path, err := validateLocalFile(path, opts.Limits)
	if err != nil {
		return MediaInfo{}, err
	}
	ctx, cancel := opts.deadline(ctx)
	defer cancel()
	tool := opts.FFprobe
	if tool == "" {
		tool = "ffprobe"
	}
	const tagNames = "title,artist,album,track,date,genre"
	data, err := opts.runTool(ctx, path, tool, 1<<20, "-v", "error", "-protocol_whitelist", "file", "-show_entries", "format=duration,bit_rate:format_tags="+tagNames+":stream=index,codec_type,codec_name,width,height,duration,sample_rate,channels,bit_rate:stream_tags=language,handler_name,"+tagNames+":stream_disposition=default,forced,attached_pic", "-of", "json", path)
	if err != nil {
		return MediaInfo{}, err
	}
	var raw struct {
		Format struct {
			Duration string            `json:"duration"`
			BitRate  string            `json:"bit_rate"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
		Streams []struct {
			Index       int               `json:"index"`
			Type        string            `json:"codec_type"`
			Codec       string            `json:"codec_name"`
			Width       int               `json:"width"`
			Height      int               `json:"height"`
			Duration    string            `json:"duration"`
			SampleRate  string            `json:"sample_rate"`
			Channels    int               `json:"channels"`
			BitRate     string            `json:"bit_rate"`
			Tags        map[string]string `json:"tags"`
			Disposition struct {
				Default     int `json:"default"`
				Forced      int `json:"forced"`
				AttachedPic int `json:"attached_pic"`
			} `json:"disposition"`
		} `json:"streams"`
	}
	if err = json.Unmarshal(data, &raw); err != nil {
		return MediaInfo{}, err
	}
	duration := func(s string) time.Duration {
		v, _ := strconv.ParseFloat(s, 64)
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > float64((1<<63-1)/int64(time.Second)) {
			return 0
		}
		return time.Duration(v * float64(time.Second))
	}
	number := func(s string) int64 {
		v, _ := strconv.ParseInt(s, 10, 64)
		return max(v, 0)
	}
	info := MediaInfo{Duration: duration(raw.Format.Duration)}
	var streamDuration time.Duration // the longest audio or video stream
	var audioTags map[string]string
	for _, s := range raw.Streams {
		tag := func(name string) string { return tagValue(s.Tags, name) }
		switch {
		case s.Type == "subtitle":
			title := tag("title")
			if title == "" {
				title = tag("handler_name")
			}
			info.Subtitles = append(info.Subtitles, SubtitleStream{Index: len(info.Subtitles), StreamIndex: s.Index, Codec: s.Codec, Language: captionPlainText(tag("language")), Title: captionPlainText(title), Default: s.Disposition.Default != 0, Forced: s.Disposition.Forced != 0})
		case s.Type == "video" && s.Disposition.AttachedPic != 0:
			// A cover is a picture, not video: no dimension check, no duration.
			if !info.HasCover {
				info.cover = coverStream{s.Index, s.Width, s.Height}
			}
			info.HasCover = true
		case s.Type == "video":
			if err = checkDimensions(s.Width, s.Height, opts.Limits); err != nil {
				return MediaInfo{}, err
			}
			if info.VideoCodec == "" {
				info.videoIndex = s.Index
				info.VideoCodec = s.Codec
				info.Width = s.Width
				info.Height = s.Height
			}
			streamDuration = max(streamDuration, duration(s.Duration))
		case s.Type == "audio":
			if !info.HasAudio {
				info.AudioCodec = s.Codec
				info.SampleRate = int(min(number(s.SampleRate), math.MaxInt32))
				info.Channels = max(s.Channels, 0)
				info.BitRate = number(s.BitRate)
				audioTags = s.Tags
			}
			info.HasAudio = true
			streamDuration = max(streamDuration, duration(s.Duration))
		}
	}
	if info.Duration == 0 {
		info.Duration = streamDuration
	}
	if info.BitRate == 0 {
		info.BitRate = number(raw.Format.BitRate)
	}
	for _, field := range []struct {
		name string
		dst  *string
	}{{"title", &info.Tags.Title}, {"artist", &info.Tags.Artist}, {"album", &info.Tags.Album}, {"track", &info.Tags.Track}, {"date", &info.Tags.Date}, {"genre", &info.Tags.Genre}} {
		*field.dst = tagText(tagValue(raw.Format.Tags, field.name))
		if *field.dst == "" {
			*field.dst = tagText(tagValue(audioTags, field.name))
		}
	}
	return info, nil
}

// tagValue finds a tag by name whatever its case: Vorbis comments are upper-case.
func tagValue(tags map[string]string, name string) string {
	for k, v := range tags {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

// tagText makes a tag plain, one line and at most 256 runes.
func tagText(s string) string {
	s = strings.Join(strings.Fields(captionPlainText(s)), " ")
	if r := []rune(s); len(r) > 256 {
		s = strings.TrimSpace(string(r[:256]))
	}
	return s
}

// FrameAt decodes one frame at or after t without a terminal or libmpv. It uses
// ffprobe then ffmpeg, never plays audio, and returns an owned image. A timestamp
// at/after EOF returns an error. Tool absence is reported to the caller.
func FrameAt(ctx context.Context, path string, t time.Duration, opts HeadlessOptions) (image.Image, error) {
	frames, err := extractFrames(ctx, path, []time.Duration{t}, opts, true)
	if err != nil {
		return nil, err
	}
	return frames[0], nil
}
