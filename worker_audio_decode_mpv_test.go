//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"nimbleterminal.dev/ntmediabox"
)

// soundEvent is one message of the worker, and when it came. Exactly one of the
// other fields is set.
type soundEvent struct {
	at     time.Time
	status *ntmediabox.Status
	state  *ntmediabox.AudioState
	chunk  *ntmediabox.AudioChunk
	white  *bool // a picture, and whether it is a flash
}

// soundSession records what a real worker in its real sandbox sends, in order.
type soundSession struct {
	c      *ntmediabox.Client
	hold   chan time.Duration // the host does not read for so long
	mu     sync.Mutex
	events []soundEvent
}

func startSoundSession(t *testing.T) *soundSession {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config{worker: WorkerConfig{WorkerPath: exe, WorkerArgs: []string{testWorkerArg}, StagePath: testSandboxStage(t)}}
	conn, closeHelper, err := defaultWorkerStarter(cfg, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeHelper() })
	s := &soundSession{hold: make(chan time.Duration, 1)}
	add := func(e soundEvent) {
		select {
		case d := <-s.hold:
			time.Sleep(d)
		default:
		}
		e.at = time.Now()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.events = append(s.events, e)
	}
	s.c = ntmediabox.NewClientWithOptions(conn, ntmediabox.ClientOptions{
		OnStatus:     func(st ntmediabox.Status) { add(soundEvent{status: &st}) },
		OnFrame:      func(f ntmediabox.Frame) { white := f.Image.Pix[0] > 128; add(soundEvent{white: &white}) },
		OnAudioState: func(st ntmediabox.AudioState) { add(soundEvent{state: &st}) },
		OnAudio: func(c ntmediabox.AudioChunk) {
			c.Samples = slices.Clone(c.Samples)
			add(soundEvent{chunk: &c})
		},
	})
	t.Cleanup(func() { _ = s.c.Close() })
	for _, err := range []error{s.c.Handshake(ntmediabox.KindAV), s.c.Resize(160, 90)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *soundSession) recorded() []soundEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// play plays a clip to its end and returns what came.
func (s *soundSession) play(t *testing.T, clip []byte) []soundEvent {
	t.Helper()
	return s.feed(t, ntmediabox.StreamRequest{}, func(ctx context.Context, stream *ntmediabox.Stream) error {
		if _, err := stream.Write(ctx, clip); err != nil {
			return err
		}
		return stream.End()
	})
}

// playPaced plays f as req asks and returns what came, with when.
func (s *soundSession) playPaced(t *testing.T, req ntmediabox.StreamRequest, f pacedFeed) []soundEvent {
	t.Helper()
	return s.feed(t, req, func(ctx context.Context, stream *ntmediabox.Stream) error {
		return writePaced(ctx, stream, f, time.Now())
	})
}

// feed plays the stream that write writes and ends, and returns what came.
func (s *soundSession) feed(t *testing.T, req ntmediabox.StreamRequest, write func(context.Context, *ntmediabox.Stream) error) []soundEvent {
	t.Helper()
	stream, err := s.c.OpenStream(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.c.Play(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	go func() { _ = write(ctx, stream) }() // when it fails, no Ended comes
	for {
		select {
		case <-s.c.Dead():
			t.Fatalf("the worker died: %v", s.c.Err())
		case <-ctx.Done():
			t.Fatal("the clip did not end")
		case <-time.After(20 * time.Millisecond):
		}
		events := s.recorded()
		for i := len(events) - 1; i >= 0; i-- {
			if st := events[i].status; st != nil {
				if st.State == ntmediabox.Failed {
					t.Fatalf("failed: %s", st.Err)
				}
				if st.State == ntmediabox.Ended {
					return events
				}
				break
			}
		}
	}
}

func chunksOf(events []soundEvent) (chunks []ntmediabox.AudioChunk) {
	for _, e := range events {
		if e.chunk != nil {
			chunks = append(chunks, *e.chunk)
		}
	}
	return chunks
}

func statesOf(events []soundEvent) (states []ntmediabox.AudioState) {
	for _, e := range events {
		if e.state != nil {
			states = append(states, *e.state)
		}
	}
	return states
}

func framesTime(n int) time.Duration {
	return time.Duration(n) * time.Second / ntmediabox.AudioSampleRate
}

// checkSteady wants 48 kHz stereo without a hole or an overlap over 5 ms.
func checkSteady(t *testing.T, chunks []ntmediabox.AudioChunk) {
	t.Helper()
	if len(chunks) == 0 {
		t.Fatal("no sound")
	}
	next := chunks[0].PTS
	for i, c := range chunks {
		if c.Channels != 2 {
			t.Fatalf("chunk %d has %d channels", i, c.Channels)
		}
		if d := (c.PTS - next).Abs(); d > 5*time.Millisecond {
			t.Fatalf("chunk %d is at %s and should be at %s", i, c.PTS, next)
		}
		next = c.PTS + framesTime(len(c.Samples)/2)
	}
}

type beep struct {
	at time.Duration
	hz float64
}

// findBeeps finds the beeps by their samples, on the clock of the chunks.
func findBeeps(chunks []ntmediabox.AudioChunk) (beeps []beep) {
	const loud = 3000
	quiet := framesTime(ntmediabox.AudioSampleRate) // for how long, so far
	var tone []int16                                // what follows the last beep's start
	pitch := func() {
		if len(beeps) == 0 || beeps[len(beeps)-1].hz != 0 || len(tone) < 80*48 {
			return
		}
		crossings := 0
		for i := 20 * 48; i < 80*48; i++ {
			if tone[i-1] < 0 && tone[i] >= 0 {
				crossings++
			}
		}
		beeps[len(beeps)-1].hz = float64(crossings) / 0.06
	}
	for _, c := range chunks {
		for i := 0; i < len(c.Samples); i += 2 {
			v := c.Samples[i]
			if v > loud || v < -loud {
				if quiet >= 50*time.Millisecond {
					beeps = append(beeps, beep{at: c.PTS + framesTime(i/2)})
					tone = tone[:0]
				}
				quiet = 0
			} else {
				quiet += framesTime(1)
			}
			tone = append(tone, v)
			pitch()
		}
	}
	return beeps
}

// clipTimes are times of a clip as its container has them, read with ffprobe.
type clipTimes struct {
	start   time.Duration // what Status.Position counts from
	picture time.Duration // the first picture, which is a flash
	sound   time.Duration // the first packet of sound
}

func (b beeps) timesOf(t *testing.T, clip []byte) (c clipTimes) {
	t.Helper()
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe reads the clips' times")
	}
	cmd := exec.Command(ffprobe, "-v", "error", "-show_entries", "format=start_time:packet=codec_type,pts_time", "-of", "json", "-")
	cmd.Stdin = bytes.NewReader(clip)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Packets []struct {
			Type string `json:"codec_type"`
			Time string `json:"pts_time"`
		}
		Format struct {
			Start string `json:"start_time"`
		}
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	seconds := func(s string) time.Duration {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		return time.Duration(f * float64(time.Second))
	}
	if b.format == "ts" { // libmpv does not look for the start of an MP4, nor of a live stream
		c.start = seconds(probe.Format.Start)
	}
	first := func(kind string) time.Duration {
		for _, p := range probe.Packets {
			if p.Type == kind {
				return seconds(p.Time)
			}
		}
		t.Fatalf("no %s in the clip", kind)
		return 0
	}
	c.picture, c.sound = first("video"), first("audio")
	return c
}

// beepTimes says when the clip's beeps are due on the clock of Status.Position,
// but for the one at second 0: libmpv's clock may be past it by the time that
// it can be read. An AAC track begins with a frame that is not in the source.
func (b beeps) beepTimes(t *testing.T, clip []byte) (at []time.Duration) {
	t.Helper()
	c := b.timesOf(t, clip)
	rate := b.rate
	if rate == 0 {
		rate = 48000
	}
	zero := c.sound + 1024*time.Second/time.Duration(rate) - b.soundFrom - c.start
	for i := 1; i < b.seconds; i++ {
		at = append(at, zero+time.Duration(i)*time.Second)
	}
	return at
}

// checkBeeps wants a beep of 1 kHz at each of these times, within 5 ms, and no
// other from half a second before the first.
func checkBeeps(t *testing.T, chunks []ntmediabox.AudioChunk, want []time.Duration) {
	t.Helper()
	got := findBeeps(chunks)
	for len(got) > 0 && got[0].at < want[0]-500*time.Millisecond {
		got = got[1:]
	}
	if len(got) != len(want) {
		t.Fatalf("%d beeps, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if d := (got[i].at - want[i]).Abs(); d > 5*time.Millisecond {
			t.Errorf("a beep is at %s, want %s", got[i].at, want[i])
		}
		if got[i].hz < 980 || got[i].hz > 1020 {
			t.Errorf("the beep at %s has %.0f Hz", got[i].at, got[i].hz)
		}
	}
}

// beepsFrom leaves out the beeps that are due before from. One must be left.
func beepsFrom(t *testing.T, due []time.Duration, from time.Duration) []time.Duration {
	t.Helper()
	for i, at := range due {
		if at >= from {
			return due[i:]
		}
	}
	t.Fatalf("no beep is left to check from %s on: %v", from, due)
	return nil
}

func TestMPVStreamAudioTimes(t *testing.T) {
	t.Parallel()
	for name, b := range map[string]beeps{
		"ts":                  {format: "ts"},
		"fmp4":                {format: "fmp4"},
		"ts, 44.1 kHz mono":   {format: "ts", rate: 44100, channels: 1},
		"fmp4, 44.1 kHz mono": {format: "fmp4", rate: 44100, channels: 1},
		"ts, 5.1":             {format: "ts", channels: 6},
		"ts from 1000 s":      {format: "ts", from: 1000 * time.Second},
		"fmp4 from 1000 s":    {format: "fmp4", from: 1000 * time.Second},
		"ts, later sound":     {format: "ts", soundFrom: 500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b.seconds = 4
			clip := b.clip(t)
			times := b.timesOf(t, clip)
			if times.sound < b.from-time.Second {
				t.Fatalf("the clip's sound starts at %s", times.sound)
			}
			events := startSoundSession(t).play(t, clip)
			if states := statesOf(events); len(states) != 1 || states[0].Channels != 2 || states[0].Rate != 48000 {
				t.Fatalf("states %+v", states)
			}
			chunks := chunksOf(events)
			checkSteady(t, chunks)
			checkBeeps(t, chunks, b.beepTimes(t, clip))
			// Roughly, since a status is not of the very picture that follows it:
			// the flashes are where the beeps are.
			var position time.Duration
			white, flashes := false, 0
			for _, e := range events {
				if e.status != nil {
					position = e.status.Position
				}
				if e.white == nil {
					continue
				}
				if *e.white && !white {
					want := times.picture - times.start + time.Duration(flashes)*time.Second
					if d := position - want; d < -90*time.Millisecond || d > 130*time.Millisecond {
						t.Errorf("flash %d comes at %s, want %s", flashes, position, want)
					}
					flashes++
				}
				white = *e.white
			}
			if flashes != 4 {
				t.Errorf("%d flashes", flashes)
			}
		})
	}
}

func TestMPVStreamAudioLead(t *testing.T) {
	t.Parallel()
	events := startSoundSession(t).play(t, beeps{format: "ts", seconds: 5}.clip(t))
	var last ntmediabox.Status
	n := 0
	for _, e := range events {
		if e.status != nil {
			last = *e.status
		}
		if e.chunk == nil {
			continue
		}
		lead := e.chunk.PTS - last.Position
		if lead > 550*time.Millisecond {
			t.Errorf("sound for %s came at %s", e.chunk.PTS, last.Position)
		}
		if last.State == ntmediabox.Playing && last.Position > 500*time.Millisecond {
			n++
			if lead < 400*time.Millisecond {
				t.Errorf("sound for %s came only at %s", e.chunk.PTS, last.Position)
			}
		}
	}
	if n < 100 {
		t.Fatalf("only %d chunks in steady playback", n)
	}
}

func TestMPVStreamAudioWaitsForTheClock(t *testing.T) {
	t.Parallel()
	b := beeps{format: "ts", seconds: 2, soundFrom: 500 * time.Millisecond}
	clip := b.clip(t)
	times := b.timesOf(t, clip)
	loaded := false
	var chunks []ntmediabox.AudioChunk
	for _, e := range startSoundSession(t).play(t, clip) {
		if e.status != nil && e.status.State != ntmediabox.Idle && e.status.State != ntmediabox.Loading {
			loaded = true
		}
		if e.chunk != nil {
			if !loaded {
				t.Fatalf("sound for %s came before the clock ran", e.chunk.PTS)
			}
			chunks = append(chunks, *e.chunk)
		}
	}
	if len(chunks) == 0 {
		t.Fatal("no sound")
	}
	if at := chunks[0].PTS - (times.sound - times.start); at.Abs() > 5*time.Millisecond || chunks[0].PTS < 450*time.Millisecond {
		t.Fatalf("the first sound is at %s, and the track starts at %s", chunks[0].PTS, times.sound-times.start)
	}
}

// MPEG-TS counts to 2^33 and then starts from zero.
func testWrap(t *testing.T, before time.Duration, seconds int) {
	const muxerDelay = 1400 * time.Millisecond // what ffmpeg adds
	const wrap = (1 << 33) * time.Second / 90000
	b := beeps{format: "ts", seconds: seconds, from: wrap - muxerDelay - before}
	clip := b.clip(t)
	start := b.timesOf(t, clip).start
	if start > 0 { // times just before the wrap are called negative
		start -= wrap
	}
	if d := (start + before).Abs(); d > 100*time.Millisecond {
		t.Fatalf("the clip starts %s from the wrap, not %s before it", start, before)
	}
	chunks := chunksOf(startSoundSession(t).play(t, clip))
	checkSteady(t, chunks)
	checkBeeps(t, chunks, b.beepTimes(t, clip))
}

func TestMPVStreamAudioWraps(t *testing.T) {
	t.Parallel()
	testWrap(t, 4*time.Second, 7)
}

func TestMPVStreamAudioWrapsLater(t *testing.T) {
	if os.Getenv("NTVIDEO_TEST_LONG") == "" {
		t.Skip("set NTVIDEO_TEST_LONG to play for a minute")
	}
	t.Parallel()
	testWrap(t, 63*time.Second, 67)
}

func TestMPVStreamAudioChangesKind(t *testing.T) {
	t.Parallel()
	t.Run("mono to stereo", func(t *testing.T) {
		t.Parallel()
		// The same tracks go on with sound of another kind, as when a station
		// switches to a commercial.
		one := beeps{format: "ts", seconds: 3, rate: 44100, channels: 1}
		two := beeps{format: "ts", seconds: 4, from: 3 * time.Second}
		first, second := one.clip(t), two.clip(t)
		chunks := chunksOf(startSoundSession(t).play(t, slices.Concat(first, second)))
		if len(chunks) == 0 {
			t.Fatal("no sound")
		}
		later := two.timesOf(t, second).start - one.timesOf(t, first).start
		want := one.beepTimes(t, first)
		for i, at := range two.beepTimes(t, second) {
			if i == 0 {
				want = append(want, at+later-time.Second)
			}
			want = append(want, at+later)
		}
		checkBeeps(t, chunks, want)
		// Where the kind changes the tracks overlap in the file. Nowhere else
		// may the sound jump.
		next, jumps := chunks[0].PTS, 0
		for _, c := range chunks {
			if (c.PTS - next).Abs() > 5*time.Millisecond {
				jumps++
			}
			next = c.PTS + framesTime(len(c.Samples)/2)
		}
		if jumps > 1 {
			t.Errorf("the sound jumps %d times", jumps)
		}
	})
	t.Run("HE-AAC", func(t *testing.T) {
		t.Parallel()
		b := beeps{format: "ts", seconds: 4, sound: []string{"-c:a", "aac_at", "-profile:a", "4", "-b:a", "64k"}}
		clip := b.clip(t)
		chunks := chunksOf(startSoundSession(t).play(t, clip))
		checkSteady(t, chunks)
		// This encoder's own delay is not in the times that ffmpeg writes, so
		// what counts is that all beeps are off by the same.
		want, off := b.beepTimes(t, clip), time.Duration(0)
		for _, got := range findBeeps(chunks) {
			if d := got.at - want[0]; d.Abs() < 150*time.Millisecond {
				off = d
			}
		}
		for i := range want {
			want[i] += off
		}
		checkBeeps(t, chunks, want)
	})
}

func TestMPVStreamAudioStates(t *testing.T) {
	t.Parallel()
	const seconds = 4
	for name, c := range map[string]struct {
		clip   func(t *testing.T) []byte
		sound  bool   // some sound comes first
		reason string // part of it; "none" for an empty one
	}{
		"no track": {reason: "none", clip: func(t *testing.T) []byte {
			return runFFmpeg(t, append([]string{"-f", "lavfi", "-t", "4", "-i", "color=black:s=160x90:r=25", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "25"}, container("ts")...)...)
		}},
		"unknown codec": {reason: "decoder", clip: func(t *testing.T) []byte {
			clip := beeps{format: "fmp4", seconds: seconds}.clip(t)
			for _, name := range []string{"mp4a", "esds"} { // both name the codec
				if !bytes.Contains(clip, []byte(name)) {
					t.Fatalf("no %s to change", name)
				}
				clip = bytes.Replace(clip, []byte(name), []byte("zzzz"), 1)
			}
			return clip
		}},
		"broken track": {reason: "cannot be decoded", clip: func(t *testing.T) []byte {
			return beeps{format: "fmp4", seconds: seconds, sound: []string{"-c:a", "aac", "-bsf:a", "noise=amount=1"}}.clip(t)
		}},
		"breaks off": {sound: true, reason: "cannot be decoded", clip: func(t *testing.T) []byte {
			return beeps{format: "fmp4", seconds: seconds, sound: []string{"-c:a", "aac", "-bsf:a", "noise=amount='gte(n,70)'"}}.clip(t)
		}},
		"8 MiB a second": {sound: true, reason: "too much sound", clip: func(t *testing.T) []byte {
			return beeps{format: "fmp4", seconds: seconds, sound: []string{"-af", "aformat=channel_layouts=7.1:sample_rates=131072", "-c:a", "pcm_f64le"}}.clip(t)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clip := c.clip(t)
			s := startSoundSession(t)
			start := time.Now()
			events := s.play(t, clip)
			took := time.Since(start)
			states := statesOf(events)
			if len(states) == 0 {
				t.Fatal("no word about the sound")
			}
			last := states[len(states)-1]
			if last.Channels != 0 || c.reason != "none" && !strings.Contains(last.Reason, c.reason) || c.reason == "none" && last.Reason != "" {
				t.Errorf("states %+v, want the reason %q", states, c.reason)
			}
			t.Logf("%q", last.Reason)
			if chunks := chunksOf(events); c.sound != (len(chunks) > 0) {
				t.Errorf("%d chunks of sound", len(chunks))
			}
			pictures := 0
			for _, e := range events {
				if e.white != nil {
					pictures++
				}
			}
			t.Logf("%d pictures in %s", pictures, took)
			if pictures < seconds*20 || took > (seconds+3)*time.Second {
				t.Errorf("%d pictures in %s", pictures, took)
			}
		})
	}
}

func TestMPVStreamAudioLate(t *testing.T) {
	t.Parallel()
	b := beeps{format: "ts", seconds: 6}
	clip := b.clip(t)
	s := startSoundSession(t)
	go func() {
		time.Sleep(2500 * time.Millisecond)
		s.hold <- 1500 * time.Millisecond // some of it goes into buffers on the way
	}()
	var position, before, jump time.Duration
	var chunks []ntmediabox.AudioChunk
	for _, e := range s.play(t, clip) {
		if e.status != nil {
			if e.status.Position-position > jump {
				before, jump = position, e.status.Position-position
			}
			position = e.status.Position
		}
		if e.chunk != nil {
			if end := e.chunk.PTS + framesTime(len(e.chunk.Samples)/2); end < position {
				t.Errorf("sound until %s came at %s", end, position)
			}
			chunks = append(chunks, *e.chunk)
		}
	}
	if jump < 700*time.Millisecond {
		t.Fatalf("the worker was held for only %s", jump)
	}
	var after []ntmediabox.AudioChunk
	for _, c := range chunks {
		if c.PTS > before+jump {
			after = append(after, c)
		}
	}
	checkBeeps(t, after, beepsFrom(t, b.beepTimes(t, clip), before+jump))
}

func TestMPVStreamAudioUnknownVersion(t *testing.T) {
	clip := beeps{format: "ts", seconds: 1}.clip(t)
	defer func(v uint32) { avVersions[1].major = v }(avVersions[1].major)
	avVersions[1].major = 1
	d := newSoundDecoder(t)
	if err := d.LoadStream(ntmediabox.StreamRequest{}, bytes.NewReader(clip)); err != nil {
		t.Fatal(err)
	}
	picture, reason := false, ""
	for deadline := time.Now().Add(10 * time.Second); !picture || reason == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("picture %v, reason %q", picture, reason)
		}
		if _, due := d.AudioChunk(); due {
			t.Fatal("sound with an unknown version")
		}
		if st, known := d.AudioState(); known {
			if st.Channels != 0 {
				t.Fatalf("state %+v", st)
			}
			reason = st.Reason
		}
		if _, err := d.Status(); err != nil {
			t.Fatal(err)
		}
		pix, _, _, err := d.Frame(160, 90)
		if err != nil {
			t.Fatal(err)
		}
		picture = picture || pix != nil
	}
	if !strings.Contains(reason, "libavcodec 63.") {
		t.Fatalf("the reason is %q", reason)
	}
}

// liveChunk is a chunk of a live stream's sound, with what the host had been
// told when it came.
type liveChunk struct {
	ntmediabox.AudioChunk
	at     time.Time
	lead   time.Duration // its time less the last position
	played time.Duration // the last position less the first while Playing; 0 before
}

func liveChunks(events []soundEvent) (chunks []liveChunk) {
	var last, first *ntmediabox.Status
	for _, e := range events {
		if e.status != nil {
			last = e.status
			if first == nil && last.State == ntmediabox.Playing {
				first = last
			}
		}
		if e.chunk != nil {
			c := liveChunk{AudioChunk: *e.chunk, at: e.at, lead: e.chunk.PTS - last.Position}
			if last.State == ntmediabox.Playing {
				c.played = last.Position - first.Position
			}
			chunks = append(chunks, c)
		}
	}
	return chunks
}

// soundAndBreaks says how much sound came, and how often it was marked as not
// going on after the first chunk.
func soundAndBreaks(chunks []liveChunk) (sound time.Duration, breaks int) {
	for i, c := range chunks {
		sound += framesTime(len(c.Samples) / 2)
		if i > 0 && c.Discontinuity {
			breaks++
		}
	}
	return sound, breaks
}

// handFed is a live stream's sound whose packets and position a test sets, so
// that no clock and no feed run.
type handFed struct {
	a     *streamAudio
	rest  []unsafe.Pointer // packets of AAC that have not been given
	count int              // of all packets
}

func newHandFed(t *testing.T) *handFed {
	t.Helper()
	a := readAll(t, beeps{format: "ts0", seconds: 3}.clip(t), true)
	h := &handFed{a: a, rest: a.packets, count: len(a.packets)} // the reader has ended
	a.packets, a.packetBytes = nil, 0
	t.Cleanup(func() { h.give(t, len(h.rest)) }) // to be freed
	if st, known := a.state(); known {
		t.Fatalf("state %+v without a clock", st)
	}
	a.decoder.clock = true
	return h
}

// at is when packet i is due.
func (h *handFed) at(i int) time.Duration { return framesTime(i * 1024) }

func (h *handFed) give(t *testing.T, n int) {
	t.Helper()
	for _, p := range h.rest[:n] {
		if err := h.a.push(p); err != nil {
			t.Fatal(err)
		}
	}
	h.rest = h.rest[n:]
}

// due returns what comes when the position is pos.
func (h *handFed) due(t *testing.T, pos time.Duration) (chunks []ntmediabox.AudioChunk) {
	t.Helper()
	h.a.decoder.pos = pos
	for c, ok := h.a.chunk(); ok; c, ok = h.a.chunk() {
		chunks = append(chunks, c)
	}
	bytes := 0
	for _, p := range h.a.packets {
		bytes += int(avInt32(p, avPacketSize)) + soundPacketCost
	}
	if h.a.packetBytes != bytes {
		t.Fatalf("%d bytes counted, and %d wait", h.a.packetBytes, bytes)
	}
	return chunks
}

// check wants the sound of the packets from first to last without a hole. Only
// its first chunk may be marked, and is when the sound jumps there.
func (h *handFed) check(t *testing.T, chunks []ntmediabox.AudioChunk, first, last int, jumps bool) {
	t.Helper()
	checkSteady(t, chunks)
	for i, c := range chunks {
		if c.Discontinuity != (jumps && i == 0) {
			t.Errorf("chunk %d at %s: Discontinuity is %v", i, c.PTS, c.Discontinuity)
		}
	}
	from, to := chunks[0].PTS, chunks[len(chunks)-1].PTS
	if (from-h.at(first)).Abs() > 5*time.Millisecond || (to-h.at(last)).Abs() > 5*time.Millisecond {
		t.Errorf("the sound goes from %s to %s, want from %s to %s", from, to, h.at(first), h.at(last))
	}
}

func TestMPVLiveStreamAudioKeepsTheNewest(t *testing.T) {
	h := newHandFed(t)
	h.give(t, 8)
	h.check(t, h.due(t, 0), 0, 7, true)
	h.give(t, 24) // 491 ms: no backlog yet
	h.check(t, h.due(t, 100*time.Millisecond), 8, 11, false)
	h.give(t, 6) // 13 to 37 wait, which is 512 ms
	h.check(t, h.due(t, 600*time.Millisecond), 30, 35, true)
	h.give(t, len(h.rest)) // over 2 s
	if chunks := h.due(t, 650*time.Millisecond); len(chunks) != 0 {
		t.Fatalf("sound for %s at 650ms", chunks[0].PTS)
	}
	h.check(t, h.due(t, h.at(h.count-8)-100*time.Millisecond), h.count-8, h.count-6, true)
}

// Sound that comes well before its picture waits for its time. That is no
// backlog, however long the stream goes on so.
func TestMPVLiveStreamAudioWaitsForItsTime(t *testing.T) {
	const early = 400 * time.Millisecond // so much waits, past what is released
	h := newHandFed(t)
	var chunks []ntmediabox.AudioChunk
	longest := 0
	for pos := -liveSoundLead - early; pos < h.at(h.count); pos += time.Second / 30 {
		n := 0
		for n < len(h.rest) && h.at(h.count-len(h.rest)+n) <= pos+liveSoundLead+early {
			n++
		}
		h.give(t, n)
		chunks = append(chunks, h.due(t, pos)...)
		longest = max(longest, len(h.a.packets))
	}
	h.check(t, chunks, 0, h.count-1, true)
	if waited := h.at(longest); waited < early-50*time.Millisecond {
		t.Errorf("no more than %s waited", waited)
	}
}

// A live stream's sound comes just before its picture, and its times are those
// of the stream itself, as Status.Position is.
func TestMPVLiveStreamAudioLead(t *testing.T) {
	t.Parallel()
	for name, from := range map[string]time.Duration{"from 0": 0, "from 1000 s": 1000 * time.Second} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := beeps{format: "ts0", seconds: 6, from: from}
			clip := b.clip(t)
			events := startSoundSession(t).playPaced(t, ntmediabox.StreamRequest{Live: true}, pacedFeed{clip: clip, seconds: b.seconds})
			var leads []time.Duration
			for _, c := range liveChunks(events) {
				if c.played <= time.Second {
					continue
				}
				leads = append(leads, c.lead)
				if c.lead > 200*time.Millisecond { // 150 ms, and one round of the worker
					t.Errorf("sound for %s came %s early", c.PTS, c.lead)
				}
			}
			if len(leads) < 50 {
				t.Fatalf("only %d chunks in steady playback", len(leads))
			}
			slices.Sort(leads)
			t.Logf("%d chunks came between %s and %s early, half of them %s", len(leads), leads[0], leads[len(leads)-1], leads[len(leads)/2])
			chunks := chunksOf(events)
			checkSteady(t, chunks)
			checkBeeps(t, chunks, beepsFrom(t, b.beepTimes(t, clip), chunks[0].PTS))
		})
	}
}

// After late data the sound goes on with the newest, as the picture does. What
// was held is left out, and does not come in pieces or all at once.
func TestMPVLiveStreamAudioFollowsASkip(t *testing.T) {
	t.Parallel()
	for _, held := range []time.Duration{time.Second, 3 * time.Second} {
		t.Run(held.String(), func(t *testing.T) {
			t.Parallel()
			testSoundAfterHold(t, held)
		})
	}
}

func testSoundAfterHold(t *testing.T, held time.Duration) {
	b := beeps{format: "ts0", seconds: 12}
	clip := b.clip(t)
	events := startSoundSession(t).playPaced(t, ntmediabox.StreamRequest{Live: true}, pacedFeed{clip, b.seconds, 3 * time.Second, held})
	chunks := liveChunks(events)
	sound, breaks := soundAndBreaks(chunks)
	t.Logf("%s of sound with %d breaks", sound, breaks)
	if rest := 12*time.Second - held; sound < rest-2*time.Second || sound > rest+500*time.Millisecond {
		t.Errorf("%s of sound came of 12 s with %s held", sound, held)
	}
	if breaks < 1 || breaks > 3 {
		t.Errorf("%d breaks after the first chunk", breaks)
	}
	var after []ntmediabox.AudioChunk
	end := events[len(events)-1].at
	for _, c := range chunks {
		if end.Sub(c.at) > 2*time.Second {
			continue
		}
		after = append(after, c.AudioChunk)
		if c.lead > 200*time.Millisecond {
			t.Errorf("sound for %s came %s early", c.PTS, c.lead)
		}
	}
	if len(after) < 50 {
		t.Fatalf("only %d chunks in the last 2 s", len(after))
	}
	checkSteady(t, after)
	checkBeeps(t, after, beepsFrom(t, b.beepTimes(t, clip), after[0].PTS))
}

// Sound comes soon after the first picture, or after its own start when that is
// later: a track of which nothing has come yet is not taken for none.
func TestMPVLiveStreamAudioStartsSoon(t *testing.T) {
	t.Parallel()
	for name, b := range map[string]beeps{
		"AAC":            {},
		"Opus":           {sound: []string{"-c:a", "libopus", "-b:a", "128k"}},
		"AAC, 1 s later": {soundFrom: time.Second},
		// In longer fragments the sound comes too long after its picture.
		"AAC in MP4": {format: "fmp4", fragment: 40 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b.seconds = 6
			if b.format == "" {
				b.format = "ts0"
			}
			events := startSoundSession(t).playPaced(t, ntmediabox.StreamRequest{Live: true}, pacedFeed{clip: b.clip(t), seconds: b.seconds})
			chunks := liveChunks(events)
			if len(chunks) == 0 {
				t.Fatalf("no sound: %+v", statesOf(events))
			}
			for _, e := range events {
				if e.status == nil || e.status.State != ntmediabox.Playing {
					continue
				}
				took := chunks[0].at.Sub(e.at)
				t.Logf("sound from %s on came %s after the first word of playing", chunks[0].PTS, took)
				if took > b.soundFrom+300*time.Millisecond {
					t.Errorf("the first sound came %s after the first word of playing", took)
				}
				return
			}
			t.Fatal("it never played")
		})
	}
}

func TestMPVLiveStreamWithoutSound(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("sound works only on macOS so far")
	}
	clip := streamClip(t, "ts", 3, "320x180")
	events := startSoundSession(t).playPaced(t, ntmediabox.StreamRequest{Live: true}, pacedFeed{clip: clip, seconds: 3}) // to Ended
	if states := statesOf(events); len(states) != 1 || states[0].Channels != 0 || states[0].Reason != "" {
		t.Errorf("states %+v", states)
	}
	if n := len(chunksOf(events)); n != 0 {
		t.Errorf("%d chunks of sound", n)
	}
}
