//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"strings"
	"testing"
)

func TestCheckAVVersions(t *testing.T) {
	version := func(major, minor uint32) uint32 { return major<<16 | minor<<8 | 100 }
	good := []uint32{version(63, 1), version(63, 24), version(61, 0), version(7, 255)}
	if err := checkAVVersions(good[0], good[1], good[2], good[3]); err != nil {
		t.Fatalf("the versions that were checked are refused: %v", err)
	}
	for i, name := range []string{"libavformat", "libavcodec", "libavutil", "libswresample"} {
		for _, by := range []int{-1, 1} {
			v := append([]uint32(nil), good...)
			major := uint32(int(v[i]>>16) + by)
			v[i] = version(major, 5)
			err := checkAVVersions(v[0], v[1], v[2], v[3])
			if err == nil {
				t.Fatalf("%s %d was accepted", name, major)
			}
			if !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), ".5") {
				t.Errorf("%v does not name %s and its version", err, name)
			}
		}
	}
}
