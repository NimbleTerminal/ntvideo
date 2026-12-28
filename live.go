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
