//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/ntmediabox"
)

// soundEvent is one message of the worker. Exactly one field is set.
type soundEvent struct {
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
	stream, err := s.c.OpenStream(ntmediabox.StreamRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.c.Play(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	go func() {
		if _, err := stream.Write(ctx, clip); err == nil {
			_ = stream.End()
		}
	}()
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
	if b.format == "ts" { // libmpv does not look for the start of an MP4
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
	want := b.beepTimes(t, clip)
	for len(want) > 0 && want[0] < before+jump {
		want = want[1:]
	}
	if len(want) == 0 {
		t.Fatal("no beep is left to check")
	}
	checkBeeps(t, after, want)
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
