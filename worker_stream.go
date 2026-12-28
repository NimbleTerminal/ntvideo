package ntvideo

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"

	"nimbleterminal.dev/ntmediabox"
)

// streamOptions are the libmpv options of a stream. It has no size and cannot
// seek, so what libmpv reads ahead is bounded and what it has played is
// dropped. The host's window does the rest: when this is full, the pipe is.
var streamOptions = [][2]string{
	{"cache", "yes"},
	{"cache-secs", "30"},
	{"demuxer-max-bytes", "32MiB"},
	{"demuxer-max-back-bytes", "0"},
}

// liveStreamOptions follow streamOptions for a live stream, which is played as
// it arrives. They are spelled out because libmpv's low-latency profile differs
// between versions. A second demuxer-lavf-o replaces the first, so this one
// repeats the whitelist.
var liveStreamOptions = [][2]string{
	{"demuxer-lavf-probe-info", "nostreams"},
	{"demuxer-lavf-analyzeduration", "0.1"},
	{"demuxer-lavf-o", "protocol_whitelist=file,fflags=+nobuffer"},
	{"cache-pause", "no"},
	{"video-latency-hacks", "yes"},
	{"vd-lavc-threads", "1"},
	{"untimed", "yes"},
}

// streamOptionsFor is the libmpv options of a stream, live or not.
func streamOptionsFor(live bool) [][2]string {
	if !live {
		return streamOptions
	}
	return slices.Concat(streamOptions, liveStreamOptions)
}

// LoadStream implements ntmediabox.StreamDecoder. The backend reads the bytes
// from a pipe that this decoder makes and owns. No path or address is involved,
// so the worker's sandbox and libmpv's own restrictions stay as they are.
func (d *workerDecoder) LoadStream(req ntmediabox.StreamRequest, r io.Reader) error {
	if runtime.GOOS == "windows" || runtime.GOOS == "js" {
		return errors.New("ntvideo: streams need macOS or Linux")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosed
	}
	_ = d.unload()
	libraryPath, err := workerLibraryPath(d.dir, d.opts.LibraryPath)
	if err != nil {
		return err
	}
	out, in, err := os.Pipe()
	if err != nil {
		return err
	}
	d.streamIn, d.streamOut = in, out
	d.captionNames = nil
	d.b, err = d.create(config{
		libraryPath:  libraryPath,
		volume:       1,
		muted:        true,
		disableHW:    true,
		disableAudio: true,
		limits:       d.limits(req.Limits),
		stream:       out,
		live:         req.Live,
	})
	if err != nil {
		d.b = nil // not a typed nil
		_ = d.unload()
		return err
	}
	if err := d.b.Load(Source{}); err != nil {
		_ = d.unload()
		return err
	}
	if d.opts.StreamAudio {
		// The sound gets a copy of what libmpv gets. It takes the bytes at once
		// or not at all, so libmpv never waits for it.
		d.audio = startStreamAudio(libraryPath, req.Live)
		r = io.TeeReader(r, d.audio)
	}
	go func(audio *streamAudio) {
		// Ends when r does, or when unload closes the pipe under it.
		_, _ = io.Copy(in, r)
		_ = in.Close()
		if audio != nil {
			audio.CloseWrite()
		}
	}(d.audio)
	return nil
}

// unload closes the backend and its pipe. The caller holds mu. libmpv may be
// reading the pipe: closing the write end first makes that read return, and
// the read end stays open until libmpv is gone, so that its descriptor number
// cannot come to mean another file.
func (d *workerDecoder) unload() error {
	if d.audio != nil {
		d.audio.close() // in the same order, for a pipe of its own
		d.audio = nil
	}
	if d.streamIn != nil {
		_ = d.streamIn.Close()
	}
	var err error
	if d.b != nil {
		err = d.b.Close()
		d.b = nil
	}
	if d.streamOut != nil {
		_ = d.streamOut.Close()
	}
	d.streamIn, d.streamOut = nil, nil
	return err
}

// limits narrows the worker's own limits by a request's.
func (d *workerDecoder) limits(req ntmediabox.Limits) Limits {
	lim := d.opts.Limits.normalized()
	if req.MaxFileBytes > 0 {
		lim.MaxFileBytes = min(lim.MaxFileBytes, req.MaxFileBytes)
	}
	if req.MaxWidth > 0 {
		lim.MaxWidth = min(lim.MaxWidth, req.MaxWidth)
	}
	if req.MaxHeight > 0 {
		lim.MaxHeight = min(lim.MaxHeight, req.MaxHeight)
	}
	if req.MaxPixels > 0 {
		lim.MaxPixels = min(lim.MaxPixels, req.MaxPixels)
	}
	return lim
}

// streamURL is how libmpv is told to read a pipe. Nothing else makes one:
// validateLocalFile accepts only files.
func streamURL(pipe *os.File) string { return fmt.Sprintf("fd://%d", pipe.Fd()) }
