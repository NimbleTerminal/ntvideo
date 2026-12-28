package ntvideo

import (
	"testing"
	"time"
)

func TestLiveDraw(t *testing.T) {
	const soon, due = 5 * time.Millisecond, drawInterval
	for _, c := range []struct {
		name                          string
		newPicture, mustDraw, skipped bool
		sinceDraw                     time.Duration
		draw, skip                    bool
	}{
		{"a new picture when one is due", true, false, false, due, true, false},
		{"a new picture too soon is taken undrawn", true, false, false, soon, false, true},
		{"a resize or redraw is always drawn", false, true, false, soon, true, false},
		{"a new picture with a resize is drawn", true, true, false, soon, true, false},
		{"the newest is drawn once it is due", false, false, true, due, true, false},
		{"a skipped picture waits its turn", false, false, true, soon, false, false},
		{"nothing new, nothing skipped", false, false, false, due, false, false},
	} {
		if draw, skip := liveDraw(c.newPicture, c.mustDraw, c.skipped, c.sinceDraw); draw != c.draw || skip != c.skip {
			t.Errorf("%s: draw %v skip %v", c.name, draw, skip)
		}
	}
}

func TestSoundToDrop(t *testing.T) {
	ms := func(v ...int) (d []time.Duration) {
		for _, x := range v {
			d = append(d, time.Duration(x)*time.Millisecond)
		}
		return d
	}
	upTo := func(last int) (d []time.Duration) { // packets 20 ms apart, from 0
		for x := 0; x <= last; x += 20 {
			d = append(d, ms(x)...)
		}
		return d
	}
	for _, c := range []struct {
		name  string
		times []time.Duration
		want  int
	}{
		{"nothing waits", nil, 0},
		{"one packet", ms(500), 0},
		{"as much as is kept", ms(0, 20, 40, 60, 80, 100, 120, 140, 160), 0},
		{"three seconds after a hiccup", upTo(3000), 142}, // keeps 2840..3000
		{"a jump ahead in the times", ms(0, 20, 40, 90000, 90020), 3},
		{"the times begin again", ms(5000, 5020, 0, 20), 2},
		{"early sound that waits for its time", upTo(400), 0},
		{"just over the backlog", upTo(520), 18}, // keeps 360..520
	} {
		if got := soundToDrop(c.times, liveSoundBacklog, liveSoundKeep); got != c.want {
			t.Errorf("%s: %d", c.name, got)
		}
	}
}
