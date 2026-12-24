//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"testing"
	"time"
)

// placeFrames gives frames of 20 ms, stamped as stamp says, to a decoder, and
// returns how far from its place each one went.
func placeFrames(n int, stamp func(i int) time.Duration) (off []time.Duration) {
	const length = 20 * time.Millisecond
	d := soundDecoder{}
	for i := range n {
		due := time.Duration(i) * length
		at := d.place(due + stamp(i))
		off = append(off, at-due)
		d.next, d.running = at+length, true
		if d.off != 0 {
			d.offFor += length
		}
	}
	return off
}

func TestSoundPlace(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	for name, c := range map[string]struct {
		stamp func(i int) time.Duration
		want  func(i int) time.Duration
	}{
		"rounded to milliseconds": {
			func(i int) time.Duration { return ms(i%3 - 1) },
			func(i int) time.Duration { return ms(-1) }, // as the first
		},
		"guessed with another rate between true ones": {
			func(i int) time.Duration { return time.Duration(i%16) * 2 * time.Millisecond },
			func(i int) time.Duration { return 0 },
		},
		"30 ms later from the 100th on": {
			func(i int) time.Duration { return ms(30 * (i / 100)) },
			func(i int) time.Duration {
				if i < 150 { // believed after a second
					return 0
				}
				return ms(30)
			},
		},
		"a hole of 200 ms": {
			func(i int) time.Duration { return ms(200 * (i / 100)) },
			func(i int) time.Duration { return ms(200 * (i / 100)) },
		},
		"back by 60 ms": {
			func(i int) time.Duration { return ms(-60 * (i / 100)) },
			func(i int) time.Duration { return ms(-60 * (i / 100)) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			for i, off := range placeFrames(200, c.stamp) {
				if want := c.want(i); (off-want).Abs() > 2*time.Millisecond && (i < 149 || i > 151) {
					t.Fatalf("frame %d went %s from its place, want %s", i, off, want)
				}
			}
		})
	}
}
