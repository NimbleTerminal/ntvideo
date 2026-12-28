//go:build (darwin || linux) && (amd64 || arm64)

package ntvideo

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/go-webgpu/goffi/ffi"
	"github.com/go-webgpu/goffi/types"
)

// FFmpeg's structs are not a stable ABI: a field can move with a new major
// version of the library that has it. The offsets below were checked with a C
// program against the versions in avVersions, and no struct is touched when
// any library has another major version.

var avVersions = [...]struct {
	name  string
	major uint32
}{{"libavformat", 63}, {"libavcodec", 63}, {"libavutil", 61}, {"libswresample", 7}}

// Offsets in bytes.
const (
	avFormatStreamCount = 44 // AVFormatContext.nb_streams
	avFormatStreams     = 48
	avStreamIndex       = 8
	avStreamParameters  = 16
	avStreamTimeBase    = 32
	avStreamDiscard     = 68
	avPacketTime        = 8 // AVPacket.pts
	avPacketSize        = 32
	avPacketStreamIndex = 36
	avParametersCodec   = 4  // AVCodecParameters.codec_id
	avFrameData         = 96 // extended_data
	avFrameSamples      = 112
	avFrameFormat       = 116
	avFrameRate         = 180
	avFrameBestTime     = 304 // best_effort_timestamp
	avFrameLayout       = 384 // ch_layout, a channelLayout
)

const (
	avErrorAgain     = -int32(syscall.EAGAIN)
	avMediaTypeAudio = 1
	avDiscardAll     = 48
	avErrorEOF       = -541478725
	avChannelsNative = 1 // AV_CHANNEL_ORDER_NATIVE
	avSampleS16      = 1
	avNoTime         = -1 << 63
)

func avInt32(p unsafe.Pointer, offset uintptr) int32 { return *(*int32)(unsafe.Add(p, offset)) }

func avPointer(p unsafe.Pointer, offset uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Add(p, offset))
}

// checkAVVersions takes what the libraries say their versions are.
func checkAVVersions(format, codec, util, resample uint32) error {
	for i, got := range [...]uint32{format, codec, util, resample} {
		if want := avVersions[i]; got>>16 != want.major {
			return fmt.Errorf("%s %d.%d is not supported, only %d", want.name, got>>16, got>>8&0xff, want.major)
		}
	}
	return nil
}

// avLibrary is the FFmpeg that libmpv itself uses.
type avLibrary struct {
	handle    unsafe.Pointer
	functions map[string]*mpvFunction
}

type avFunction struct {
	name   string
	result *types.TypeDescriptor
	args   []*types.TypeDescriptor
}

// openAVLibrary finds FFmpeg's functions through the libmpv at libmpvPath, or
// where libmpv is found when that is empty. It checks the versions before
// anything else.
func openAVLibrary(libmpvPath string) (*avLibrary, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("sound works only on macOS so far")
	}
	lib := &avLibrary{functions: make(map[string]*mpvFunction)}
	var err error
	for _, name := range libraryNames(libmpvPath) {
		if lib.handle, err = ffi.LoadLibrary(name); err == nil {
			break
		}
	}
	if lib.handle == nil {
		return nil, fmt.Errorf("libmpv: %w", err)
	}
	ptr, integer, void := types.PointerTypeDescriptor, types.SInt32TypeDescriptor, types.VoidTypeDescriptor
	version := types.UInt32TypeDescriptor
	var versions [len(avVersions)]uint32
	for i, name := range [...]string{"avformat_version", "avcodec_version", "avutil_version", "swresample_version"} {
		if err = lib.find(avFunction{name, version, nil}); err == nil {
			err = lib.functions[name].call(unsafe.Pointer(&versions[i]))
		}
		if err != nil {
			lib.close()
			return nil, err
		}
	}
	if err := checkAVVersions(versions[0], versions[1], versions[2], versions[3]); err != nil {
		lib.close()
		return nil, err
	}
	args := func(a ...*types.TypeDescriptor) []*types.TypeDescriptor { return a }
	for _, f := range []avFunction{
		{"av_strerror", integer, args(integer, ptr, types.UInt64TypeDescriptor)},
		{"av_dict_set", integer, args(ptr, ptr, ptr, integer)},
		{"av_dict_free", void, args(ptr)},
		{"avformat_open_input", integer, args(ptr, ptr, ptr, ptr)},
		{"avformat_find_stream_info", integer, args(ptr, ptr)},
		{"avformat_close_input", void, args(ptr)},
		{"av_find_best_stream", integer, args(ptr, integer, integer, integer, ptr, integer)},
		{"av_read_frame", integer, args(ptr, ptr)},
		{"av_packet_alloc", ptr, nil},
		{"av_packet_unref", void, args(ptr)},
		{"av_packet_free", void, args(ptr)},
		{"avcodec_parameters_alloc", ptr, nil},
		{"avcodec_parameters_copy", integer, args(ptr, ptr)},
		{"avcodec_parameters_free", void, args(ptr)},
		{"avcodec_find_decoder", ptr, args(integer)},
		{"avcodec_alloc_context3", ptr, args(ptr)},
		{"avcodec_parameters_to_context", integer, args(ptr, ptr)},
		{"av_opt_set", integer, args(ptr, ptr, ptr, integer)},
		{"avcodec_open2", integer, args(ptr, ptr, ptr)},
		{"avcodec_send_packet", integer, args(ptr, ptr)},
		{"avcodec_receive_frame", integer, args(ptr, ptr)},
		{"avcodec_free_context", void, args(ptr)},
		{"av_frame_alloc", ptr, nil},
		{"av_frame_free", void, args(ptr)},
		{"swr_alloc_set_opts2", integer, args(ptr, ptr, integer, integer, ptr, integer, integer, integer, ptr)},
		{"swr_init", integer, args(ptr)},
		{"swr_get_delay", types.SInt64TypeDescriptor, args(ptr, types.SInt64TypeDescriptor)},
		{"swr_get_out_samples", integer, args(ptr, integer)},
		{"swr_convert", integer, args(ptr, ptr, integer, ptr, integer)},
		{"swr_free", void, args(ptr)},
	} {
		if err := lib.find(f); err != nil {
			lib.close()
			return nil, err
		}
	}
	return lib, nil
}

func (l *avLibrary) find(f avFunction) error {
	fn := new(mpvFunction)
	var err error
	if fn.symbol, err = ffi.GetSymbol(l.handle, f.name); err == nil {
		err = ffi.PrepareCallInterface(&fn.cif, types.DefaultCall, f.result, f.args)
	}
	if err != nil {
		return fmt.Errorf("incompatible FFmpeg: %w", err)
	}
	l.functions[f.name] = fn
	return nil
}

// close gives the library back. It accepts a nil l.
func (l *avLibrary) close() {
	if l != nil && l.handle != nil {
		_ = ffi.FreeLibrary(l.handle)
		l.handle = nil
	}
}

// integer calls a function that returns an int, where a negative one is an
// error. An argument is a pointer to its value.
func (l *avLibrary) integer(name string, args ...unsafe.Pointer) (int32, error) {
	code, err := l.functions[name].integer(args...)
	if err == nil && code < 0 {
		err = l.err(code)
	}
	return code, err
}

func (l *avLibrary) pointer(name string, args ...unsafe.Pointer) (unsafe.Pointer, error) {
	var p unsafe.Pointer
	if err := l.functions[name].call(unsafe.Pointer(&p), args...); err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%s: out of memory", name)
	}
	return p, nil
}

// free calls one of the functions that take a pointer to a pointer, free what
// that points to, and clear it.
func (l *avLibrary) free(name string, p *unsafe.Pointer) {
	if *p != nil {
		pp := unsafe.Pointer(p)
		_ = l.functions[name].call(nil, unsafe.Pointer(&pp))
		*p = nil
	}
}

func (l *avLibrary) freePacket(p unsafe.Pointer) { l.free("av_packet_free", &p) }

// avError is what one of FFmpeg's functions returned.
type avError struct {
	code int32
	text string
}

func (e *avError) Error() string { return e.text }

func isAVError(err error, code int32) bool {
	var e *avError
	return errors.As(err, &e) && e.code == code
}

func (l *avLibrary) err(code int32) error {
	text := make([]byte, 128) // zeroed, and FFmpeg ends it
	p, n := unsafe.Pointer(&text[0]), uint64(len(text)-1)
	if _, err := l.functions["av_strerror"].integer(unsafe.Pointer(&code), unsafe.Pointer(&p), unsafe.Pointer(&n)); err != nil {
		return err
	}
	runtime.KeepAlive(text)
	e := &avError{code: code, text: goString(p)}
	if e.text == "" {
		e.text = fmt.Sprintf("error %d", code)
	}
	return e
}
