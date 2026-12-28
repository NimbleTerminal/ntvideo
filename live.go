package ntvideo

import "time"

// libmpv hands over a picture only when asked, and waits for each one to be
// taken. A live stream is asked much faster than its pictures come, so that late
// ones are gone through at once, and drawn no faster than any other video.
const (
	liveAskInterval = 2 * time.Millisecond
	drawInterval    = time.Second / 30
)

// liveDraw decides one round of a live stream's render loop: whether to draw,
// and whether to skip, which is to take libmpv's new picture undrawn. mustDraw is
// for a new size or a redraw, skipped says that the newest picture was taken
// undrawn, and sinceDraw is the time since the last drawing.
func liveDraw(newPicture, mustDraw, skipped bool, sinceDraw time.Duration) (draw, skip bool) {
	draw = mustDraw || (newPicture || skipped) && sinceDraw >= drawInterval
	return draw, newPicture && !draw
}

// A live stream's sound keeps to the newest as its picture does. After late
// data the picture is soon past the old sound, which would only be in the way.
const (
	// liveSoundLead is soundLead for a live stream, whose picture is shown as
	// soon as it comes: sound has little time to be early in.
	liveSoundLead = 150 * time.Millisecond

	// liveSoundBacklog is how much sound may wait before the older part of it is
	// left out, and liveSoundKeep how much is kept then. The first is far longer,
	// because not all sound that waits is late: where a feed has its sound well
	// before its picture, it waits until it is no more than liveSoundLead early.
	// Taken for a backlog, it would be left out just before its time. That still
	// happens to sound that comes earlier than both together, 650 ms. As
	// measured with ffmpeg's muxing, which has sound about 60 ms early as it is,
	// sound written 0.5 s earlier comes and 0.6 s earlier is lost.
	liveSoundBacklog = 500 * time.Millisecond
	liveSoundKeep    = 160 * time.Millisecond
)

// soundToDrop is how many packets of a live stream's sound to leave out, from
// the front: none unless more than backlog waits, and then all but the newest
// keep. times are those of the packets that wait. What counts as waiting, or is
// kept, is the longest run at the end whose times are all so close to the last
// one, so that a stream whose times jump goes on with the new ones.
func soundToDrop(times []time.Duration, backlog, keep time.Duration) int {
	before := func(within time.Duration) int { // how many are not in that run
		n := len(times)
		for n > 0 && (times[len(times)-1]-times[n-1]).Abs() <= within {
			n--
		}
		return n
	}
	if before(backlog) == 0 {
		return 0
	}
	return before(keep)
}
