//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"nimbleterminal.dev/ntmediabox"
)

// beeps describes a test stream: white and a 1 kHz tone for the first 100 ms
// of every second, else black and silent.
type beeps struct {
	format    string // "ts", "ts0" or "fmp4"
	seconds   int
	from      time.Duration // the times in the file start here
	soundFrom time.Duration // the sound track starts this much later
	rate      int           // 48000
	channels  int           // 2
	sound     []string      // ffmpeg's options for the sound track; AAC
	fragment  time.Duration // an "fmp4" begins one at least this often, not only with a keyframe
}

func ffmpegOrSkip(t *testing.T) string {
	t.Helper()
	if os.Getenv("NTVIDEO_TEST_FILE") == "" {
		t.Skip("set NTVIDEO_TEST_FILE")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("sound works only on macOS so far")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg makes the test streams")
	}
	return ffmpeg
}

func runFFmpeg(t *testing.T, args ...string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "clip")
	if b, err := exec.Command(ffmpegOrSkip(t), append(append([]string{"-v", "error"}, args...), out)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v: %s", args, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (b beeps) tone() string {
	rate, channels := b.rate, b.channels
	if rate == 0 {
		rate = 48000
	}
	if channels == 0 {
		channels = 2
	}
	expr := make([]string, channels)
	for i := range expr {
		// t counts from the start of the track.
		expr[i] = fmt.Sprintf("0.5*sin(2*PI*1000*t)*lt(mod(t+%f\\,1)\\,0.1)", b.soundFrom.Seconds())
	}
	layout := map[int]string{1: "mono", 2: "stereo", 6: "5.1"}[channels]
	return fmt.Sprintf("aevalsrc=%s:s=%d:c=%s", strings.Join(expr, "|"), rate, layout)
}

func container(format string) []string {
	if format == "fmp4" {
		return []string{"-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4"}
	}
	if format == "ts0" { // its times start at 0 and not, as ffmpeg has it, at 1.4 s
		return []string{"-muxdelay", "0", "-f", "mpegts"}
	}
	return []string{"-f", "mpegts"}
}

func (b beeps) clip(t *testing.T) []byte {
	t.Helper()
	length := strconv.Itoa(b.seconds)
	args := []string{
		"-f", "lavfi", "-t", length, "-i", "color=black:s=160x90:r=25,drawbox=enable='lt(mod(t,1),0.1)':color=white:t=fill",
		"-itsoffset", fmt.Sprint(b.soundFrom.Seconds()), "-f", "lavfi", "-t", fmt.Sprint(float64(b.seconds) - b.soundFrom.Seconds()), "-i", b.tone(),
		"-map", "0:v", "-map", "1:a", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "25",
	}
	if b.sound == nil {
		args = append(args, "-c:a", "aac", "-b:a", "128k")
	}
	args = append(args, b.sound...)
	if b.fragment > 0 {
		args = append(args, "-frag_duration", strconv.FormatInt(b.fragment.Microseconds(), 10))
	}
	if b.format != "fmp4" {
		args = append(args, "-output_ts_offset", fmt.Sprint(b.from.Seconds()))
	}
	clip := runFFmpeg(t, append(args, container(b.format)...)...)
	if b.format == "fmp4" {
		delayFragments(t, clip, uint64(b.from/time.Second))
	}
	return clip
}

// delayFragments moves the times of a fragmented MP4, which ffmpeg always
// starts at zero.
func delayFragments(t *testing.T, clip []byte, seconds uint64) {
	t.Helper()
	scales := map[uint32]uint64{} // the units in a second, by track
	var track uint32
	var walk func(b []byte)
	walk = func(b []byte) {
		for len(b) >= 8 {
			n := binary.BigEndian.Uint32(b)
			body := b[8:n]
			switch string(b[4:8]) {
			case "moov", "trak", "mdia", "moof", "traf":
				walk(body)
			case "tkhd", "mdhd": // version 0, as ffmpeg writes them
				if v := binary.BigEndian.Uint32(body[12:]); string(b[4:8]) == "tkhd" {
					track = v
				} else {
					scales[track] = uint64(v)
				}
			case "tfhd":
				track = binary.BigEndian.Uint32(body[4:])
			case "tfdt":
				if body[0] != 1 || scales[track] == 0 {
					t.Fatalf("a fragment of track %d without 64-bit times", track)
				}
				binary.BigEndian.PutUint64(body[4:], binary.BigEndian.Uint64(body[4:])+seconds*scales[track])
			}
			b = b[n:]
		}
	}
	walk(clip)
}

// readAll has a stream's sound read to its end without decoding it.
func readAll(t *testing.T, clip []byte, live bool) *streamAudio {
	t.Helper()
	a := startStreamAudio("", live)
	t.Cleanup(a.close)
	_, _ = a.Write(clip)
	a.CloseWrite()
	select {
	case <-a.readerDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the reader did not finish")
	}
	return a
}

func TestMPVStreamAudioPackets(t *testing.T) {
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe counts the packets")
	}
	for _, format := range []string{"ts", "fmp4"} {
		t.Run(format, func(t *testing.T) {
			clip := beeps{format: format, seconds: 3}.clip(t)
			file := filepath.Join(t.TempDir(), "clip")
			if err := os.WriteFile(file, clip, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "a", "-count_packets", "-show_entries", "stream=index,nb_read_packets", "-of", "default=nw=1:nk=1", file).Output()
			if err != nil {
				t.Fatal(err)
			}
			var index, want int
			if _, err := fmt.Sscan(string(out), &index, &want); err != nil {
				t.Fatalf("%v: %q", err, out)
			}
			a := readAll(t, clip, false)
			if reason, over := a.ended(); over {
				t.Fatalf("no sound: %q", reason)
			}
			got := 0
			for {
				p, ok := a.next()
				if !ok {
					break
				}
				if i := avInt32(p, avPacketStreamIndex); int(i) != index {
					t.Fatalf("a packet of track %d, want only those of track %d", i, index)
				}
				a.lib.freePacket(p)
				got++
			}
			if got != want || want == 0 {
				t.Fatalf("%d packets, want %d", got, want)
			}
		})
	}
}

// soundDecoder is a decoder in this process, so that it can be looked into.
func newSoundDecoder(t *testing.T) *workerDecoder {
	t.Helper()
	d := NewWorkerDecoder(t.TempDir(), PlayerOptions{StreamAudio: true}).(*workerDecoder)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestMPVBlockedReadHoldsNothingUp(t *testing.T) {
	clip := beeps{format: "ts", seconds: 3}.clip(t)
	d := newSoundDecoder(t)
	r, w := io.Pipe()
	defer w.Close()
	if err := d.LoadStream(ntmediabox.StreamRequest{}, r); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(clip[:len(clip)/2]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // now it waits for more
	if reason, over := d.audio.ended(); over {
		t.Fatalf("no sound: %q", reason)
	}
	for range 20 {
		start := time.Now()
		runtime.GC()
		if d := time.Since(start); d > 100*time.Millisecond {
			t.Fatalf("a garbage collection took %s", d)
		}
		start = time.Now()
		if _, err := d.Status(); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 100*time.Millisecond {
			t.Fatalf("a status took %s", d)
		}
	}
}

func TestMPVStreamAudioCloses(t *testing.T) {
	clip := beeps{format: "ts", seconds: 2}.clip(t)
	d := newSoundDecoder(t)
	play := func(n int) {
		t.Helper()
		r, w := io.Pipe()
		if err := d.LoadStream(ntmediabox.StreamRequest{}, r); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			if _, err := w.Write(clip[:n]); err != nil {
				t.Fatal(err)
			}
		}
		if n == len(clip) {
			_ = w.Close()
		}
		start := time.Now()
		if err := d.Unload(); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("closing after %d bytes took %s", n, took)
		}
		_ = r.CloseWithError(ntmediabox.ErrStreamClosed)
	}
	settled := func() (goroutines, files int) {
		time.Sleep(100 * time.Millisecond) // the goroutines that copied are on their way out
		return runtime.NumGoroutine(), openDescriptors(t)
	}
	sizes := []int{0, 1000, len(clip)}
	for _, n := range sizes { // libraries open some of their own
		play(n)
	}
	goroutines, files := settled()
	for i := range 50 {
		play(sizes[i%len(sizes)])
	}
	if g, f := settled(); g > goroutines || f > files {
		t.Fatalf("%d goroutines and %d descriptors before 50 streams, %d and %d after", goroutines, files, g, f)
	}
}

// externalSound is a fragmented MP4 whose tracks say that their data is in
// another file, as a QuickTime reference movie does.
func externalSound(t *testing.T, clip []byte, path string) []byte {
	t.Helper()
	pad := func(b []byte, n int) []byte { return append(b, make([]byte, n)...) }
	alias := pad([]byte("alis\x00\x00\x00\x00"), 10)
	alias = pad(append(alias, 0), 27) // volume
	alias = pad(alias, 12)            //
	alias = pad(append(alias, 0), 63) // file name
	alias = pad(alias, 16+2+2+16)     //
	alias = append(alias, 0, 2)       // absolute path
	alias = binary.BigEndian.AppendUint16(alias, uint16(len(path)))
	alias = append(alias, path...)
	if len(path)%2 != 0 {
		alias = append(alias, 0)
	}
	alias = append(alias, 0xff, 0xff, 0, 0)
	entry := append(binary.BigEndian.AppendUint32(nil, uint32(4+len(alias))), alias...)
	changed := 0
	var rewrite func(b []byte) []byte
	rewrite = func(b []byte) (out []byte) {
		for len(b) >= 8 {
			n := binary.BigEndian.Uint32(b)
			body := b[8:n]
			switch kind := string(b[4:8]); kind {
			case "moov", "trak", "mdia", "minf", "dinf":
				body = rewrite(body)
			case "dref":
				body = append(append([]byte{}, body[:8]...), entry...)
				changed++
			}
			out = binary.BigEndian.AppendUint32(out, uint32(8+len(body)))
			out = append(append(out, b[4:8]...), body...)
			b = b[n:]
		}
		return out
	}
	out := rewrite(clip)
	if changed != 2 {
		t.Fatalf("%d data references changed, want 2", changed)
	}
	return out
}

func TestMPVStreamAudioRefuses(t *testing.T) {
	tone := beeps{seconds: 1}.tone()
	clip := beeps{format: "fmp4", seconds: 1}.clip(t)
	dir := t.TempDir()
	// A pipe with a name: whoever opened it for reading would wait there.
	other := filepath.Join(dir, "other.ts")
	if err := syscall.Mkfifo(other, 0o600); err != nil {
		t.Fatal(err)
	}
	reference := externalSound(t, clip, other)
	if ffprobe, err := exec.LookPath("ffprobe"); err == nil { // the clip is what it is meant to be
		cmd := exec.Command(ffprobe, "-v", "warning", "-")
		cmd.Stdin = bytes.NewReader(reference)
		if out, _ := cmd.CombinedOutput(); !strings.Contains(string(out), "Skipped opening external track") {
			t.Fatalf("ffprobe finds no reference to another file: %s", out)
		}
	}
	for name, data := range map[string][]byte{
		"wav":                         runFFmpeg(t, "-f", "lavfi", "-t", "1", "-i", tone, "-f", "wav"),
		"mp3":                         runFFmpeg(t, "-f", "lavfi", "-t", "1", "-i", tone, "-f", "mp3"),
		"playlist":                    []byte("#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\n" + other + "\n#EXT-X-ENDLIST\n"),
		"mp4 that names another file": reference,
		"nothing at all":              nil,
		"noise":                       bytes.Repeat([]byte("ntvideo"), 10000),
	} {
		t.Run(name, func(t *testing.T) {
			a := readAll(t, data, false)
			if _, ok := a.next(); ok {
				t.Error("there are packets")
			}
			reason, over := a.ended()
			if !over || reason == "" {
				t.Errorf("ended = %q, %v, want a reason", reason, over)
			}
			t.Log(reason)
		})
	}
	if fd, err := syscall.Open(other, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); !errors.Is(err, syscall.ENXIO) {
		_ = syscall.Close(fd)
		t.Fatalf("the other file is open for reading (%v)", err)
	}
}
