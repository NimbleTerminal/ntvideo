//go:build !((darwin || linux) && (amd64 || arm64))

package ntvideo

import "nimbleterminal.dev/ntmediabox"

// streamAudio needs FFmpeg's own functions, which are called only on macOS and
// Linux. LoadStream refuses streams elsewhere, so nothing comes here.
type streamAudio struct{}

func startStreamAudio(string) *streamAudio       { return &streamAudio{} }
func (*streamAudio) Write(b []byte) (int, error) { return len(b), nil }
func (*streamAudio) CloseWrite()                 {}
func (*streamAudio) close()                      {}
func (*streamAudio) tick(backend)                {}

func (*workerDecoder) AudioState() (st ntmediabox.AudioState, known bool) { return st, false }
func (*workerDecoder) AudioChunk() (c ntmediabox.AudioChunk, due bool)    { return c, false }
