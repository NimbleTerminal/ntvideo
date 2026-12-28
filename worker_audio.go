//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"
)

const (
	maxSoundBytes   = 8 << 20 // of the stream, waiting for the second pipe
	maxSoundPackets = 8 << 20 // compressed, waiting to be decoded
	soundPacketCost = 256     // what a packet costs besides its data, about
)

// soundTrack is the track that is heard. The decoder's side owns it.
type soundTrack struct {
	parameters unsafe.Pointer // AVCodecParameters, a copy
	num, den   int32          // the unit of its times, in seconds
}

// streamAudio reads the sound out of a stream's bytes, beside libmpv. The
// picture never waits for it: when something is wrong with the sound, it ends
// with a reason.
//
// The bytes go through a queue and a second pipe to libavformat, which one
// goroutine drives (readSound). Only that goroutine touches the format context.
// All other methods belong to the goroutine that serves the connection, except
// Write and CloseWrite, which the one that copies the stream calls.
type streamAudio struct {
	live       bool // never changes
	in, out    *os.File
	stopping   chan struct{} // closed when no more bytes are wanted
	pumpDone   chan struct{}
	readerDone chan struct{}

	mu     sync.Mutex
	more   sync.Cond // the queue has got something, or its end
	queue  [][]byte
	queued int
	eof    bool
	over   bool
	reason string
	closed bool

	lib         *avLibrary
	track       *soundTrack
	packets     []unsafe.Pointer // AVPacket
	packetBytes int

	decoder soundDecoder
	gaveUp  bool // what was read before is not played either
}

// startStreamAudio never fails: what goes wrong becomes its reason.
func startStreamAudio(libmpvPath string, live bool) *streamAudio {
	return newStreamAudio(live, func(a *streamAudio, pipe *os.File) {
		if err := a.readSound(libmpvPath, pipe); err != nil {
			a.end(err.Error())
		}
	})
}

func newStreamAudio(live bool, read func(a *streamAudio, pipe *os.File)) *streamAudio {
	a := &streamAudio{live: live, stopping: make(chan struct{}), pumpDone: make(chan struct{}), readerDone: make(chan struct{})}
	a.more.L = &a.mu
	var err error
	if a.out, a.in, err = os.Pipe(); err != nil {
		close(a.pumpDone)
		close(a.readerDone)
		a.end(err.Error())
		return a
	}
	go func() {
		defer close(a.pumpDone)
		a.pump()
	}()
	go func() {
		defer close(a.readerDone)
		read(a, a.out)
	}()
	return a
}

// Write takes a copy of b. It never waits and never fails.
func (a *streamAudio) Write(b []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.over || a.closed || a.eof || len(b) == 0:
	case a.queued+len(b) > maxSoundBytes:
		a.endLocked("too much sound data waiting")
	default:
		a.queue = append(a.queue, append([]byte(nil), b...))
		a.queued += len(b)
		a.more.Signal()
	}
	return len(b), nil
}

// CloseWrite says that the stream's bytes have ended.
func (a *streamAudio) CloseWrite() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.eof = true
	a.more.Signal()
}

// pump writes the queue to the pipe.
func (a *streamAudio) pump() {
	defer a.in.Close()
	for {
		a.mu.Lock()
		for len(a.queue) == 0 && !a.eof && !a.stopped() {
			a.more.Wait()
		}
		if len(a.queue) == 0 || a.stopped() {
			a.mu.Unlock()
			return
		}
		b := a.queue[0]
		a.queue[0] = nil
		a.queue = a.queue[1:]
		a.mu.Unlock()
		if _, err := a.in.Write(b); err != nil {
			return
		}
		a.mu.Lock()
		if !a.stopped() {
			a.queued -= len(b)
		}
		a.mu.Unlock()
	}
}

func (a *streamAudio) stopped() bool { return a.over || a.closed }

// end says why there is no sound, or no more. Empty: the stream simply has
// none. The first reason counts. What was read before can still be played.
func (a *streamAudio) end(reason string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.endLocked(reason)
}

func (a *streamAudio) endLocked(reason string) {
	if a.stopped() {
		return
	}
	a.over, a.reason = true, reason
	a.stopLocked()
}

// stopLocked wants no more bytes.
func (a *streamAudio) stopLocked() {
	a.queue, a.queued = nil, 0
	close(a.stopping)
	a.more.Broadcast()
	if a.in != nil {
		_ = a.in.Close() // a write under way returns
	}
}

func (a *streamAudio) ended() (reason string, over bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reason, a.over
}

// waiting is how many bytes have not reached the pipe.
func (a *streamAudio) waiting() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queued
}

// next takes the next packet of the track, which the caller then owns.
func (a *streamAudio) next() (packet unsafe.Pointer, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.nextLocked()
}

func (a *streamAudio) nextLocked() (packet unsafe.Pointer, ok bool) {
	if len(a.packets) == 0 {
		return nil, false
	}
	packet = a.packets[0]
	a.packets[0] = nil
	a.packets = a.packets[1:]
	a.packetBytes -= int(avInt32(packet, avPacketSize)) + soundPacketCost
	return packet, true
}

// close waits until libavformat has let go of the pipe. Closing the write end
// makes its read return, and the read end stays open until then, so that its
// descriptor number cannot come to mean another file.
func (a *streamAudio) close() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	if !a.stopped() {
		a.stopLocked()
	}
	a.closed = true
	a.mu.Unlock()
	<-a.pumpDone
	<-a.readerDone
	if a.out != nil {
		_ = a.out.Close()
	}
	a.dropPackets()
	a.decoder.free(a.lib)
	if a.track != nil {
		a.lib.free("avcodec_parameters_free", &a.track.parameters)
		a.track = nil
	}
	a.lib.close()
}

func (a *streamAudio) dropPackets() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.packets {
		a.lib.freePacket(p)
	}
	a.packets, a.packetBytes = nil, 0
}

// push gives a packet to the decoder's side.
func (a *streamAudio) push(packet unsafe.Pointer) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped() { // the decoder has given up, and takes no more
		a.lib.freePacket(packet)
		return nil
	}
	a.packets = append(a.packets, packet)
	a.packetBytes += int(avInt32(packet, avPacketSize)) + soundPacketCost
	if a.packetBytes > maxSoundPackets {
		return errors.New("too much sound waiting")
	}
	return nil
}

// readSound reads the packets of a stream's best sound track until the bytes
// end. An error is why there is no sound, or no more.
func (a *streamAudio) readSound(libmpvPath string, pipe *os.File) error {
	lib, err := openAVLibrary(libmpvPath)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.lib = lib
	a.mu.Unlock()
	// Go makes its pipes non-blocking, and libavformat would ask in a loop.
	if err := syscall.SetNonblock(int(pipe.Fd()), false); err != nil {
		return err
	}

	var options unsafe.Pointer
	defer lib.free("av_dict_free", &options)
	flags := int32(0)
	settings := [][2]string{{"format_whitelist", "mpegts,mov"}, {"protocol_whitelist", "pipe"}}
	if a.live {
		// Do not read 20 pictures first to find how many come in a second. How
		// much may be read stays as it is: with a low limit, a track of which
		// nothing has come yet would be taken for none.
		settings = append(settings, [2]string{"fpsprobesize", "0"})
	}
	for _, o := range settings {
		p, name, value := unsafe.Pointer(&options), cstring(o[0]), cstring(o[1])
		if _, err := lib.integer("av_dict_set", unsafe.Pointer(&p), unsafe.Pointer(&name), unsafe.Pointer(&value), unsafe.Pointer(&flags)); err != nil {
			return err
		}
	}
	var format, none unsafe.Pointer
	formatPtr, optionsPtr := unsafe.Pointer(&format), unsafe.Pointer(&options)
	url := cstring(fmt.Sprintf("pipe:%d", pipe.Fd()))
	if _, err := lib.integer("avformat_open_input", unsafe.Pointer(&formatPtr), unsafe.Pointer(&url), unsafe.Pointer(&none), unsafe.Pointer(&optionsPtr)); err != nil {
		return fmt.Errorf("cannot open the stream: %w", err)
	}
	defer lib.free("avformat_close_input", &format)
	if _, err := lib.integer("avformat_find_stream_info", unsafe.Pointer(&format), unsafe.Pointer(&none)); err != nil {
		return fmt.Errorf("cannot read the stream: %w", err)
	}
	kind, best := int32(avMediaTypeAudio), int32(-1)
	index, err := lib.integer("av_find_best_stream", unsafe.Pointer(&format), unsafe.Pointer(&kind), unsafe.Pointer(&best), unsafe.Pointer(&best), unsafe.Pointer(&none), unsafe.Pointer(&flags))
	if count := avInt32(format, avFormatStreamCount); err != nil || index >= count {
		a.end("") // it has none
		return nil
	}
	streams := avPointer(format, avFormatStreams)
	for i := range avInt32(format, avFormatStreamCount) {
		stream := avPointer(streams, uintptr(i)*unsafe.Sizeof(streams))
		if i != index {
			*(*int32)(unsafe.Add(stream, avStreamDiscard)) = avDiscardAll
			continue
		}
		track := &soundTrack{num: avInt32(stream, avStreamTimeBase), den: avInt32(stream, avStreamTimeBase+4)}
		if track.num <= 0 || track.den <= 0 {
			return errors.New("the sound track has no unit of time")
		}
		if track.parameters, err = lib.pointer("avcodec_parameters_alloc"); err != nil {
			return err
		}
		from := avPointer(stream, avStreamParameters)
		if _, err := lib.integer("avcodec_parameters_copy", unsafe.Pointer(&track.parameters), unsafe.Pointer(&from)); err != nil {
			lib.free("avcodec_parameters_free", &track.parameters)
			return err
		}
		a.mu.Lock()
		a.track = track
		a.mu.Unlock()
	}

	for read := false; ; {
		packet, err := lib.pointer("av_packet_alloc")
		if err != nil {
			return err
		}
		_, err = lib.integer("av_read_frame", unsafe.Pointer(&format), unsafe.Pointer(&packet))
		switch {
		case isAVError(err, avErrorEOF) && read:
			lib.freePacket(packet)
			return nil
		case isAVError(err, avErrorEOF):
			lib.freePacket(packet)
			return errors.New("the sound track is empty")
		case err != nil:
			lib.freePacket(packet)
			return fmt.Errorf("cannot read the stream: %w", err)
		case avInt32(packet, avPacketStreamIndex) != index: // of a track that came later
			lib.freePacket(packet)
			continue
		}
		read = true
		if err := a.push(packet); err != nil {
			return err
		}
	}
}
