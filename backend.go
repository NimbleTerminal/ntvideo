package ntvideo

import (
	"errors"
	"image"
	"sync"
	"time"
)

// backend is owned by the engine. Implementations must return promptly from
// Poll; they must not queue an unbounded backlog of decoded video frames.
// Frame returns an owned immutable image; DOM backends return nil.
type backend interface {
	Load(Source) error
	Play() error
	Pause() error
	Seek(time.Duration) error
	SetVolume(float64) error
	SetMuted(bool) error
	SelectTrack(kind, id string) error
	Layout(CellRect, bool) error
	SetFit(FitMode) error
	Poll() (Status, error)
	Frame(width, height int) (image.Image, error)
	Close() error
}
type operation func(backend) error

// posterBackend is a backend that shows the host's poster itself: the DOM
// backend, through the <video> element's poster attribute. Native backends
// leave the poster to Model's picture.
type posterBackend interface {
	SetPoster(image.Image) error
}

// The queue is populated on the Bubble Tea event loop. A single command drains
// it in order, polls state, and renders. Close serializes with that command.
type engine struct {
	mu      sync.Mutex
	queueMu sync.Mutex
	b       backend
	cfg     config
	pending []operation
	closed  bool
	dead    bool // This build can never create a backend; operations are dropped.
	lastErr error
	// poster and posterSerial (guarded by queueMu) are the latest poster for a
	// posterBackend; posterShown (guarded by mu) is the serial it shows. A
	// poster alone does not create a backend.
	poster                    image.Image
	posterSerial, posterShown uint64
}

// setPoster records img for a posterBackend, which shows it at the next
// sample once a backend exists.
func (e *engine) setPoster(img image.Image) {
	e.queueMu.Lock()
	defer e.queueMu.Unlock()
	if !e.closed && !e.dead {
		e.poster = img
		e.posterSerial++
	}
}

func (e *engine) enqueue(op operation) {
	e.queueMu.Lock()
	defer e.queueMu.Unlock()
	if !e.closed && !e.dead {
		e.pending = append(e.pending, op)
	}
}
func (e *engine) sample(w, h int) (s Status, img image.Image) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queueMu.Lock()
	closed := e.closed
	pending := e.pending
	e.pending = nil
	poster, posterSerial := e.poster, e.posterSerial
	e.queueMu.Unlock()
	if closed {
		return Status{State: Closed, Err: ErrClosed}, nil
	}
	var err error
	if e.b == nil {
		if len(pending) == 0 {
			return Status{State: Idle, Volume: e.cfg.volume, Muted: e.cfg.muted}, nil
		}
		e.b, err = createBackend(e.cfg)
		if err != nil {
			e.queueMu.Lock()
			if errors.Is(err, ErrUnsupported) {
				// Nothing queued can ever run; stop retaining it.
				e.dead = true
				e.pending = nil
			} else {
				// Preserve queued controls for a host/backend that becomes available.
				e.pending = append(pending, e.pending...)
			}
			e.queueMu.Unlock()
			return Status{State: Failed, Err: err}, nil
		}
	}
	if len(pending) > 0 {
		e.lastErr = nil
	}
	if posterSerial != e.posterShown {
		e.posterShown = posterSerial
		if p, ok := e.b.(posterBackend); ok {
			err = p.SetPoster(poster)
		}
	}
	for _, op := range pending {
		if next := op(e.b); next != nil {
			err = next
		}
	}
	s, pollErr := e.b.Poll()
	if pollErr != nil {
		err = pollErr
	}
	if w > 0 && h > 0 {
		var frameErr error
		img, frameErr = e.b.Frame(w, h)
		if frameErr != nil {
			err = frameErr
		}
	}
	if err != nil {
		e.lastErr = err
	}
	if e.lastErr != nil {
		s.Err = e.lastErr
		s.State = Failed
	}
	return s, img
}

// close releases the backend and returns its close error. A sample holds mu
// while it calls the backend, so close waits up to closeGrace for that call:
// a healthy one takes milliseconds, and the backend is then closed before
// close returns. A call still running after the grace, such as libmpv stuck in
// a device call, must not freeze the host's event loop, which calls close:
// close returns nil, and the backend is closed once that call returns. If it
// never does, the goroutine waiting for it and the backend are leaked.
func (e *engine) close() error {
	e.queueMu.Lock()
	if e.closed {
		e.queueMu.Unlock()
		return nil
	}
	e.closed = true
	e.pending = nil
	e.poster = nil
	e.queueMu.Unlock()
	if e.mu.TryLock() {
		defer e.mu.Unlock()
		return e.closeBackend()
	}
	done := make(chan error, 1)
	go func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		done <- e.closeBackend()
	}()
	timer := time.NewTimer(closeGrace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return nil
	}
}

// closeBackend closes and drops the backend. The caller holds mu.
func (e *engine) closeBackend() error {
	b := e.b
	e.b = nil
	if b == nil {
		return nil
	}
	return b.Close()
}
