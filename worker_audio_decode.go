//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"time"
	"unsafe"

	"nimbleterminal.dev/ntmediabox"
)

const (
	// soundLead is how early the host gets sound. It has to come before its
	// picture, because the way to the ear is longer.
	soundLead = 500 * time.Millisecond

	// maxSoundFailures ends a track of which most packets cannot be decoded.
	// One that is only damaged here and there goes on.
	maxSoundFailures = 50

	// maxSoundPacketsPerCall bounds how long the worker's other duties wait
	// when much of the sound is too late: over a second of it for each call.
	maxSoundPacketsPerCall = 64

	// maxSoundFrame is the most samples that one packet can become: 10 s.
	maxSoundFrame = 10 * ntmediabox.AudioSampleRate
)

// channelLayout is AVChannelLayout.
type channelLayout struct {
	order, channels int32
	mask            uint64 // a pointer in a custom order
	opaque          uintptr
}

// soundKind is what a resampler is made for.
type soundKind struct {
	format, rate, order, channels int32
	mask                          uint64
}

// soundDecoder turns the packets of a streamAudio into samples that are due.
// It belongs to the goroutine that serves the connection.
type soundDecoder struct {
	context, frame, resampler unsafe.Pointer // AVCodecContext, AVFrame, SwrContext
	kind                      soundKind

	pos, start time.Duration // libmpv's clock, as the host last heard it
	clock      bool          // pos and start are known

	samples  []int16 // of the last frame: 48 kHz, stereo
	sent     int     // of them, in values
	at       time.Duration
	jumped   bool          // samples do not follow what was sent before
	next     time.Duration // the time after the last sample
	running  bool          // next is known
	off      time.Duration // the least that recent frames were off from next
	offFor   time.Duration // how much sound that was
	failures int           // packets that could not be decoded, less those that could
	failure  error         // the last one
}

// openDecoder prepares to decode the track. An error says why it cannot be.
func (a *streamAudio) openDecoder(track *soundTrack) error {
	lib, d := a.lib, &a.decoder
	id := avInt32(track.parameters, avParametersCodec)
	codec, err := lib.pointer("avcodec_find_decoder", unsafe.Pointer(&id))
	if err != nil {
		return errors.New("there is no decoder for this sound")
	}
	if d.context, err = lib.pointer("avcodec_alloc_context3", unsafe.Pointer(&codec)); err != nil {
		return err
	}
	if _, err := lib.integer("avcodec_parameters_to_context", unsafe.Pointer(&d.context), unsafe.Pointer(&track.parameters)); err != nil {
		return fmt.Errorf("this sound cannot be decoded: %w", err)
	}
	// Without the unit of the packets' times the decoder cannot correct a time
	// when it leaves out samples that only the encoder needed.
	name, value, flags := cstring("pkt_timebase"), cstring(fmt.Sprintf("%d/%d", track.num, track.den)), int32(0)
	if _, err := lib.integer("av_opt_set", unsafe.Pointer(&d.context), unsafe.Pointer(&name), unsafe.Pointer(&value), unsafe.Pointer(&flags)); err != nil {
		return err
	}
	var options unsafe.Pointer
	if _, err := lib.integer("avcodec_open2", unsafe.Pointer(&d.context), unsafe.Pointer(&codec), unsafe.Pointer(&options)); err != nil {
		return fmt.Errorf("this sound cannot be decoded: %w", err)
	}
	d.frame, err = lib.pointer("av_frame_alloc")
	return err
}

func (d *soundDecoder) free(lib *avLibrary) {
	if lib != nil {
		lib.free("swr_free", &d.resampler)
		lib.free("av_frame_free", &d.frame)
		lib.free("avcodec_free_context", &d.context)
	}
	d.samples, d.sent = nil, 0
}

// state is AudioDecoder's AudioState.
func (a *streamAudio) state() (ntmediabox.AudioState, bool) {
	a.mu.Lock()
	track, over, reason, waiting := a.track, a.over, a.reason, len(a.packets)
	a.mu.Unlock()
	if track != nil && a.decoder.context == nil && !a.gaveUp {
		if err := a.openDecoder(track); err != nil {
			a.giveUp(err.Error())
			over, reason = true, err.Error()
		}
	}
	d := &a.decoder
	switch {
	case over && (a.gaveUp || waiting == 0 && d.sent == len(d.samples)):
		return ntmediabox.AudioState{Reason: reason}, true
	case track != nil && d.clock:
		return ntmediabox.AudioState{Rate: ntmediabox.AudioSampleRate, Channels: 2, MaxFrames: ntmediabox.MaxAudioChunkFrames}, true
	}
	return ntmediabox.AudioState{}, false
}

// giveUp ends the sound at once, because of what has been read already.
func (a *streamAudio) giveUp(reason string) {
	a.end(reason)
	a.gaveUp = true
	a.decoder.free(a.lib)
	a.dropPackets()
}

// chunk is AudioDecoder's AudioChunk.
func (a *streamAudio) chunk() (ntmediabox.AudioChunk, bool) {
	d, lead := &a.decoder, soundLead
	if a.live {
		lead = liveSoundLead
		a.dropOld()
	}
	if d.context == nil || !d.clock || a.gaveUp {
		return ntmediabox.AudioChunk{}, false
	}
	for tries := 0; ; {
		for d.sent < len(d.samples) {
			if d.at > d.pos+lead {
				return ntmediabox.AudioChunk{}, false
			}
			part := d.samples[d.sent:min(len(d.samples), d.sent+2*ntmediabox.MaxAudioChunkFrames)]
			c := ntmediabox.AudioChunk{PTS: d.at, Discontinuity: d.jumped, Channels: 2, Samples: part}
			d.sent += len(part)
			d.at += soundTime(len(part) / 2)
			if d.at <= d.pos { // nobody can hear it any more
				d.jumped = true
				continue
			}
			d.jumped = false
			return c, true
		}
		got, err := a.decodeFrame()
		if err != nil {
			a.giveUp(err.Error())
			return ntmediabox.AudioChunk{}, false
		}
		if got {
			continue
		}
		if tries++; tries > maxSoundPacketsPerCall || !a.decodeNext() {
			return ntmediabox.AudioChunk{}, false
		}
	}
}

// dropOld keeps a live stream's sound to the newest. When more than
// liveSoundBacklog waits, it leaves out all packets but the last liveSoundKeep,
// and with them what is left of the frame before.
func (a *streamAudio) dropOld() {
	a.mu.Lock()
	defer a.mu.Unlock()
	stamp := func(p unsafe.Pointer) int64 { return *(*int64)(unsafe.Add(p, avPacketTime)) }
	first := slices.IndexFunc(a.packets, func(p unsafe.Pointer) bool { return stamp(p) != avNoTime })
	if first < 0 {
		return // nothing waits, or nothing says how old it is
	}
	// A packet without a time counts as the one before it.
	times, at := make([]time.Duration, len(a.packets)), a.trackTime(stamp(a.packets[first]))
	for i, p := range a.packets {
		if s := stamp(p); s != avNoTime {
			at = a.trackTime(s)
		}
		times[i] = at
	}
	n := soundToDrop(times, liveSoundBacklog, liveSoundKeep)
	if n == 0 {
		return
	}
	for range n {
		packet, _ := a.nextLocked()
		a.lib.freePacket(packet)
	}
	// What comes next is where its own time says, however small the hole is.
	d := &a.decoder
	d.samples, d.sent, d.jumped, d.running = d.samples[:0], 0, true, false
}

func soundTime(frames int) time.Duration {
	return time.Duration(frames) * time.Second / ntmediabox.AudioSampleRate
}

// decodeNext gives the next packet to the decoder, if there is one.
func (a *streamAudio) decodeNext() bool {
	packet, ok := a.next()
	if !ok {
		return false
	}
	_, err := a.lib.integer("avcodec_send_packet", unsafe.Pointer(&a.decoder.context), unsafe.Pointer(&packet))
	a.lib.freePacket(packet)
	if err != nil {
		a.decoder.failures++
		a.decoder.failure = err
	}
	return true
}

// decodeFrame takes a frame from the decoder and makes samples of it. It
// reports false when the decoder needs another packet first.
func (a *streamAudio) decodeFrame() (bool, error) {
	lib, d := a.lib, &a.decoder
	if d.failures >= maxSoundFailures {
		return false, fmt.Errorf("this sound cannot be decoded: %w", d.failure)
	}
	if _, err := lib.integer("avcodec_receive_frame", unsafe.Pointer(&d.context), unsafe.Pointer(&d.frame)); err != nil {
		if !isAVError(err, avErrorAgain) && !isAVError(err, avErrorEOF) {
			d.failures++
			d.failure = err
		}
		return false, nil
	}
	d.failures = max(0, d.failures-1)

	kind := soundKind{format: avInt32(d.frame, avFrameFormat), rate: avInt32(d.frame, avFrameRate)}
	layout := (*channelLayout)(unsafe.Add(d.frame, avFrameLayout))
	kind.order, kind.channels = layout.order, layout.channels
	if kind.order == avChannelsNative {
		kind.mask = layout.mask
	}
	if d.resampler == nil || kind != d.kind {
		if err := d.newResampler(lib, kind, layout); err != nil {
			return false, fmt.Errorf("this sound cannot be converted: %w", err)
		}
	}

	// What the resampler still holds of the frame before comes out first.
	base, delay := int64(time.Second), int64(0)
	if err := lib.functions["swr_get_delay"].call(unsafe.Pointer(&delay), unsafe.Pointer(&d.resampler), unsafe.Pointer(&base)); err != nil {
		return false, err
	}
	at := d.next
	if stamp := *(*int64)(unsafe.Add(d.frame, avFrameBestTime)); stamp != avNoTime {
		at = d.place(a.trackTime(stamp) - d.start - time.Duration(delay))
	} else if !d.running {
		return true, nil // nothing says when this is due
	}

	frames := avInt32(d.frame, avFrameSamples)
	room, err := lib.integer("swr_get_out_samples", unsafe.Pointer(&d.resampler), unsafe.Pointer(&frames))
	if err != nil {
		return false, err
	}
	if room > maxSoundFrame {
		return false, errors.New("a piece of this sound is too long")
	}
	if cap(d.samples) < 2*int(room) {
		d.samples = make([]int16, 2*int(room))
	}
	d.samples, d.sent = d.samples[:0], 0
	if room == 0 {
		return true, nil
	}
	out := [1]unsafe.Pointer{unsafe.Pointer(unsafe.SliceData(d.samples))}
	outs, ins := unsafe.Pointer(&out), avPointer(d.frame, avFrameData)
	n, err := lib.integer("swr_convert", unsafe.Pointer(&d.resampler), unsafe.Pointer(&outs), unsafe.Pointer(&room), unsafe.Pointer(&ins), unsafe.Pointer(&frames))
	runtime.KeepAlive(&out)
	if err != nil {
		return false, fmt.Errorf("this sound cannot be converted: %w", err)
	}
	d.samples = d.samples[:2*int(min(n, room))]
	length := soundTime(len(d.samples) / 2)
	d.jumped = d.jumped || !d.running || at != d.next
	d.at, d.next, d.running = at, at+length, true
	if d.off != 0 {
		d.offFor += length
	}
	return true, nil
}

// place says when a frame begins that is stamped with the time at. Sound that
// goes on is counted by its samples, and a stamp that is only a little off is
// not believed until all have been for a second: in MPEG-TS only one frame in
// about 16 has a time of its own, and libavformat guesses the others, wrongly
// after the sampling rate has changed.
func (d *soundDecoder) place(at time.Duration) time.Duration {
	const same, little = 5 * time.Millisecond, 50 * time.Millisecond
	off := at - d.next
	if !d.running || off.Abs() > little {
		d.off, d.offFor = 0, 0
		return at
	}
	if off.Abs() <= same {
		d.off, d.offFor = 0, 0
		return d.next
	}
	switch {
	case d.off == 0 || (d.off < 0) != (off < 0):
		d.off, d.offFor = off, 0
	case off.Abs() < d.off.Abs():
		d.off = off
	}
	if d.offFor < time.Second {
		return d.next
	}
	at = d.next + d.off
	d.off, d.offFor = 0, 0
	return at
}

// trackTime is a time of the track in Go's unit.
func (a *streamAudio) trackTime(stamp int64) time.Duration {
	seconds := float64(stamp) * float64(a.track.num) / float64(a.track.den)
	const limit = float64(1<<62) / float64(time.Second)
	return time.Duration(max(-limit, min(limit, seconds)) * float64(time.Second))
}

func (d *soundDecoder) newResampler(lib *avLibrary, kind soundKind, layout *channelLayout) error {
	lib.free("swr_free", &d.resampler)
	stereo := channelLayout{order: avChannelsNative, channels: 2, mask: 3}
	resampler, to, from := unsafe.Pointer(&d.resampler), unsafe.Pointer(&stereo), unsafe.Pointer(layout)
	format, rate := int32(avSampleS16), int32(ntmediabox.AudioSampleRate)
	var log unsafe.Pointer
	offset := int32(0)
	if _, err := lib.integer("swr_alloc_set_opts2", unsafe.Pointer(&resampler), unsafe.Pointer(&to), unsafe.Pointer(&format), unsafe.Pointer(&rate),
		unsafe.Pointer(&from), unsafe.Pointer(&kind.format), unsafe.Pointer(&kind.rate), unsafe.Pointer(&offset), unsafe.Pointer(&log)); err != nil {
		return err
	}
	if _, err := lib.integer("swr_init", unsafe.Pointer(&d.resampler)); err != nil {
		return err
	}
	d.kind = kind
	return nil
}

// AudioState implements ntmediabox.AudioDecoder.
func (d *workerDecoder) AudioState() (ntmediabox.AudioState, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.audio == nil {
		return ntmediabox.AudioState{}, false
	}
	return d.audio.state()
}

// AudioChunk implements ntmediabox.AudioDecoder.
func (d *workerDecoder) AudioChunk() (ntmediabox.AudioChunk, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.audio == nil {
		return ntmediabox.AudioChunk{}, false
	}
	return d.audio.chunk()
}

// tick tells the sound what the host is told about the picture.
func (a *streamAudio) tick(b backend) {
	if a == nil {
		return
	}
	if c, ok := b.(interface {
		streamClock() (pos, start time.Duration, ok bool)
	}); ok {
		if pos, start, ok := c.streamClock(); ok {
			a.decoder.pos, a.decoder.start, a.decoder.clock = pos, start, true
		}
	}
}
