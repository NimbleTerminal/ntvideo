package ntvideo

import (
	"bytes"
	"image"
	"image/color"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/sixel"
	"nimbleterminal.dev/ntpicture"
)

func TestTeaImagesSixelAndITerm2Lifecycle(t *testing.T) {
	if Capabilities().DOM {
		t.Skip("native terminal image protocols do not apply to DOM backend")
	}
	t.Setenv("NT_KITTY", "")
	session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
		Kitty:        ntpicture.KittyCapabilityUnsupported,
		SharedMemory: ntpicture.KittyCapabilityUnsupported,
	})
	defer session.Close()

	// Without WithTeaImages(true), Sixel discovery keeps half-block glyph output.
	defaultModel := New(
		WithTerminalSession(session),
		WithWidth(10),
		WithHeight(5),
		WithScrubber(true),
	)
	defer defaultModel.Close()
	drivePicture(t, defaultModel, defaultModel.pic.SetImage(solidFrame(color.White)))

	optIn := New(
		WithTerminalSession(session),
		WithTeaImages(true),
		WithWidth(10),
		WithHeight(5),
		WithScrubber(true),
	)
	defer optIn.Close()
	drivePicture(t, optIn, optIn.SetBounds(CellRect{X: 4, Y: 7, Cols: 10, Rows: 5}))
	drivePicture(t, optIn, optIn.pic.SetImage(solidFrame(color.White)))

	sixelMsg := tea.ImageSupportMsg{Protocol: tea.ImageProtocolSixel, CellWidth: 10, CellHeight: 20}
	drivePicture(t, defaultModel, defaultModel.Update(sixelMsg))
	drivePicture(t, optIn, optIn.Update(sixelMsg))

	if defaultModel.Transport() != "glyph" || defaultModel.TeaImages() != nil {
		t.Fatalf("default model selected TeaImages without opt-in: transport=%q images=%v", defaultModel.Transport(), defaultModel.TeaImages())
	}
	if optIn.Transport() != "sixel" {
		t.Fatalf("opt-in Transport() = %q, want sixel", optIn.Transport())
	}
	imgs := optIn.TeaImages()
	if len(imgs) != 1 {
		t.Fatalf("len(TeaImages) = %d, want 1", len(imgs))
	}
	// Height is 4 media rows because WithScrubber(true) reserves row 5.
	if imgs[0].X != 4 || imgs[0].Y != 7 || imgs[0].Width != 10 || imgs[0].Height != 4 {
		t.Fatalf("unexpected TeaImage geometry: %+v", imgs[0])
	}
	at := optIn.TeaImagesAt(12, 3)
	if len(at) != 1 || at[0].X != 12 || at[0].Y != 3 {
		t.Fatalf("unexpected TeaImagesAt geometry: %+v", at)
	}

	// Switch to iTerm2 protocol and verify render-mode cycling (glyph -> raster -> auto).
	itermMsg := tea.ImageSupportMsg{Protocol: tea.ImageProtocolITerm2, CellWidth: 10, CellHeight: 20}
	drivePicture(t, optIn, optIn.Update(itermMsg))
	if optIn.Transport() != "iterm2" {
		t.Fatalf("Transport() after iTerm2 = %q, want iterm2", optIn.Transport())
	}
	drivePicture(t, optIn, optIn.SetRenderMode(RenderGlyph))
	if optIn.Transport() != "glyph" || optIn.TeaImages() != nil {
		t.Fatalf("glyph mode still emitted TeaImages: transport=%q images=%v", optIn.Transport(), optIn.TeaImages())
	}
	drivePicture(t, optIn, optIn.SetRenderMode(RenderRaster))
	if optIn.Transport() != "iterm2" || len(optIn.TeaImages()) != 1 {
		t.Fatalf("raster mode did not select iTerm2: transport=%q images=%v", optIn.Transport(), optIn.TeaImages())
	}
	drivePicture(t, optIn, optIn.SetRenderMode(RenderAuto))
	if optIn.Transport() != "iterm2" || len(optIn.TeaImages()) != 1 {
		t.Fatalf("auto mode did not restore iTerm2: transport=%q images=%v", optIn.Transport(), optIn.TeaImages())
	}

	// Hiding removes TeaImages; showing restores them; Keep preserves them after close.
	drivePicture(t, optIn, optIn.SetVisible(false))
	if optIn.TeaImages() != nil {
		t.Fatalf("hidden widget emitted TeaImages: %+v", optIn.TeaImages())
	}
	drivePicture(t, optIn, optIn.SetVisible(true))
	if len(optIn.TeaImages()) != 1 {
		t.Fatalf("re-shown widget missing TeaImages: %+v", optIn.TeaImages())
	}
	drivePicture(t, optIn, optIn.Keep())
	if len(optIn.TeaImages()) != 1 {
		t.Fatalf("Keep() lost TeaImages: %+v", optIn.TeaImages())
	}
}

func TestRasterWaitsForSixelAndPrefersKitty(t *testing.T) {
	if Capabilities().DOM {
		t.Skip("native terminal image protocols do not apply to DOM backend")
	}
	t.Setenv("NT_KITTY", "")
	session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
		Kitty:        ntpicture.KittyCapabilityUnsupported,
		SharedMemory: ntpicture.KittyCapabilityUnsupported,
	})
	defer session.Close()

	m := New(
		WithTerminalSession(session),
		WithTeaImages(true),
		WithRenderMode(RenderRaster),
		WithKittyMedium(ntpicture.KittyMediumDirect),
		WithWidth(6),
		WithHeight(3),
	)
	defer m.Close()
	drivePicture(t, m, m.pic.SetImage(solidFrame(color.White)))
	if m.Transport() != "glyph" {
		t.Fatalf("before discovery Transport() = %q, want glyph", m.Transport())
	}

	drivePicture(t, m, m.Update(tea.ImageSupportMsg{Protocol: tea.ImageProtocolSixel, CellWidth: 10, CellHeight: 20}))
	if m.Transport() != "sixel" || len(m.TeaImages()) != 1 {
		t.Fatalf("after Sixel discovery: transport=%q images=%v", m.Transport(), m.TeaImages())
	}

	// When Kitty graphics are supported, Kitty takes precedence over Sixel/iTerm2.
	drivePicture(t, m, session.SetKittyCapability(ntpicture.KittyCapabilitySupported))
	if m.pic.Mode() != ntpicture.PictureKitty || m.TeaImages() != nil || !strings.Contains(m.View(), "\U0010EEEE") {
		t.Fatalf("Kitty did not take precedence: mode=%v transport=%q", m.pic.Mode(), m.Transport())
	}
}

func TestTeaImagesClipsPlainCaptionsAndOccluders(t *testing.T) {
	if Capabilities().DOM {
		t.Skip("native terminal image protocols do not apply to DOM backend")
	}
	t.Setenv("NT_KITTY", "")
	session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
		Kitty:         ntpicture.KittyCapabilityUnsupported,
		SharedMemory:  ntpicture.KittyCapabilityUnsupported,
		ImageProtocol: tea.ImageProtocolSixel,
	})
	defer session.Close()

	m := New(
		WithTerminalSession(session),
		WithTeaImages(true),
		WithCaptionRenderMode(CaptionRenderPlain),
		WithWidth(20),
		WithHeight(6),
	)
	defer m.Close()
	drivePicture(t, m, m.SetBounds(CellRect{X: 2, Y: 3, Cols: 20, Rows: 6}))
	drivePicture(t, m, m.pic.SetImage(solidFrame(color.RGBA{R: 100, G: 150, B: 200, A: 255})))
	m.status.CaptionText = "Hi"

	spans := captionOverlaySpans("Hi", 20, 6)
	if len(spans) != 1 {
		t.Fatalf("len(spans) = %d, want 1", len(spans))
	}
	captionRect := image.Rect(2+spans[0].x, 3+spans[0].y, 2+spans[0].x+spans[0].width, 3+spans[0].y+1)
	dialogRect := image.Rect(4, 3, 10, 5)

	slices := m.TeaImages(dialogRect)
	if len(slices) < 2 {
		t.Fatalf("expected clipped TeaImage slices, got %+v", slices)
	}
	mediaBox := image.Rect(2, 3, 22, 9)
	for y := mediaBox.Min.Y; y < mediaBox.Max.Y; y++ {
		for x := mediaBox.Min.X; x < mediaBox.Max.X; x++ {
			pt := image.Pt(x, y)
			occluded := pt.In(captionRect) || pt.In(dialogRect)
			hits := 0
			for _, im := range slices {
				if im.Clip == nil {
					t.Fatalf("expected Clip on sliced TeaImage: %+v", im)
				}
				if pt.In(*im.Clip) {
					hits++
				}
			}
			if occluded && hits != 0 {
				t.Fatalf("occluded cell %v covered by %d TeaImage slices", pt, hits)
			}
			if !occluded && hits != 1 {
				t.Fatalf("visible cell %v covered by %d TeaImage slices, want 1", pt, hits)
			}
		}
	}
}

func TestModelDrawPreservesCanvasBackgroundsAndRendersOverlays(t *testing.T) {
	if Capabilities().DOM {
		t.Skip("native terminal drawing does not apply to DOM backend")
	}
	canvasBg := color.RGBA{R: 18, G: 36, B: 72, A: 255}
	newCanvas := func(w, h int) uv.ScreenBuffer {
		scr := uv.NewScreenBuffer(w, h)
		for y := range h {
			for x := range w {
				scr.SetCell(x, y, &uv.Cell{
					Content: ".",
					Width:   1,
					Style:   uv.Style{Fg: color.White, Bg: canvasBg},
				})
			}
		}
		return scr
	}

	// 1. Placeholder + scrubber before any frame is decoded preserves canvasBg.
	placeholder := New(WithWidth(16), WithHeight(3), WithScrubber(true))
	defer placeholder.Close()
	placeholder.status = Status{State: Failed, Err: ErrUnsupported, CurrentTime: 15 * time.Second, Duration: 30 * time.Second}
	scr := newCanvas(20, 6)
	placeholder.Draw(&scr, uv.Rect(2, 1, 16, 3))
	if untouched := scr.CellAt(0, 0); untouched == nil || untouched.Content != "." {
		t.Fatalf("outside cell modified: %+v", untouched)
	}
	var topRow, scrubRow strings.Builder
	for x := 2; x < 18; x++ {
		c := scr.CellAt(x, 1)
		if c == nil || c.Style.Bg != canvasBg {
			t.Fatalf("placeholder cell (%d,1) lost canvasBg: %+v", x, c)
		}
		topRow.WriteString(c.Content)
		sc := scr.CellAt(x, 3)
		if sc == nil || sc.Style.Bg != canvasBg {
			t.Fatalf("scrubber cell (%d,3) lost canvasBg: %+v", x, sc)
		}
		scrubRow.WriteString(sc.Content)
	}
	if !strings.HasPrefix(topRow.String(), "install mpv") {
		t.Fatalf("placeholder row = %q, want install mpv hint", topRow.String())
	}
	if !strings.HasPrefix(scrubRow.String(), "[") || !strings.Contains(scrubRow.String(), "O") {
		t.Fatalf("scrubber row = %q", scrubRow.String())
	}

	// 2. Kitty mode + plain caption + scrubber + Keep.
	session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{Kitty: ntpicture.KittyCapabilitySupported})
	defer session.Close()
	m := New(
		WithTerminalSession(session),
		WithKittyMedium(ntpicture.KittyMediumDirect),
		WithCaptionRenderMode(CaptionRenderPlain),
		WithScrubber(true),
		WithWidth(12),
		WithHeight(4),
	)
	defer m.Close()
	m.status = Status{State: Paused, Duration: 10 * time.Second, CurrentTime: 5 * time.Second, CaptionText: "CC"}
	drivePicture(t, m, m.pic.SetImage(solidFrame(color.RGBA{R: 200, G: 80, B: 40, A: 255})))

	scrKitty := newCanvas(16, 6)
	m.Draw(&scrKitty, uv.Rect(1, 1, 12, 4))
	// Row 1 (first media row) has Kitty placeholder preserving canvasBg.
	kc := scrKitty.CellAt(1, 1)
	if kc == nil || !strings.HasPrefix(kc.Content, "\U0010EEEE") || kc.Style.Bg != canvasBg {
		t.Fatalf("kitty cell = %+v, want placeholder with canvasBg", kc)
	}
	// Row 3 (bottom media row, above scrubber at row 4) carries the centered " CC " caption box.
	spans := captionOverlaySpans("CC", 12, 3)
	if len(spans) != 1 {
		t.Fatalf("unexpected caption spans: %+v", spans)
	}
	ccCell := scrKitty.CellAt(1+spans[0].x+1, 1+spans[0].y)
	if ccCell == nil || ccCell.Content != "C" || ccCell.Style.Fg != ansi.BrightWhite || ccCell.Style.Bg != ansi.Black {
		t.Fatalf("caption cell = %+v, want 'C' bright-white on black", ccCell)
	}
	// Hidden without Keep clears cells while preserving canvasBg.
	drivePicture(t, m, m.SetVisible(false))
	scrHidden := newCanvas(16, 6)
	m.Draw(&scrHidden, uv.Rect(1, 1, 12, 4))
	if hc := scrHidden.CellAt(1, 1); hc == nil || hc.Content != " " || hc.Style.Bg != canvasBg {
		t.Fatalf("hidden cell = %+v, want blank with canvasBg", hc)
	}

	// Re-show and Keep: Draw continues rendering the retained frame.
	drivePicture(t, m, m.SetVisible(true))
	drivePicture(t, m, m.Keep())
	scrKept := newCanvas(16, 6)
	m.Draw(&scrKept, uv.Rect(1, 1, 12, 4))
	if keptCell := scrKept.CellAt(1, 1); keptCell == nil || !strings.HasPrefix(keptCell.Content, "\U0010EEEE") || keptCell.Style.Bg != canvasBg {
		t.Fatalf("kept cell = %+v, want retained Kitty placeholder with canvasBg", keptCell)
	}
}

func TestSetFitUpdatesTeaImagesAndSixelEncoding(t *testing.T) {
	if Capabilities().DOM {
		t.Skip("native terminal rendering")
	}
	session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
		Kitty:         ntpicture.KittyCapabilityUnsupported,
		SharedMemory:  ntpicture.KittyCapabilityUnsupported,
		ImageProtocol: tea.ImageProtocolSixel,
	})
	defer session.Close()

	// Wide 4:1 source image (red center, blue left/right edges) in a 10x10 cell box (80x160 px = 1:2 aspect).
	src := image.NewRGBA(image.Rect(0, 0, 160, 40))
	for y := range 40 {
		for x := range 160 {
			c := color.RGBA{R: 240, G: 40, B: 40, A: 255}
			if x < 20 || x >= 140 {
				c = color.RGBA{R: 20, G: 80, B: 250, A: 255}
			}
			src.SetRGBA(x, y, c)
		}
	}

	m := New(
		WithTerminalSession(session),
		WithTeaImages(true),
		WithWidth(10),
		WithHeight(10),
	)
	defer m.Close()
	drivePicture(t, m, m.pic.SetImage(src))

	containImgs := m.TeaImages()
	if len(containImgs) != 1 {
		t.Fatalf("contain len(TeaImages) = %d, want 1", len(containImgs))
	}
	if _, _, _, a := containImgs[0].Image.At(0, 0).RGBA(); a != 0 {
		t.Fatalf("contain top-left alpha = %d, want 0 (letterboxed)", a)
	}

	drivePicture(t, m, m.SetFit(FitCover))
	coverImgs := m.TeaImages()
	if len(coverImgs) != 1 || coverImgs[0].Key == containImgs[0].Key {
		t.Fatalf("cover did not produce fresh TeaImage key: %+v", coverImgs)
	}
	// Center crop of a 4:1 source into 1:2 cuts off the blue left/right edges, leaving red at (0, 0).
	if r, _, b, a := coverImgs[0].Image.At(0, 0).RGBA(); a != 0xffff || r <= b {
		t.Fatalf("cover top-left = (r=%d, b=%d, a=%d), want opaque red center crop", r, b, a)
	}

	drivePicture(t, m, m.SetFit(FitFill))
	fillImgs := m.TeaImages()
	if len(fillImgs) != 1 || fillImgs[0].Key == coverImgs[0].Key {
		t.Fatalf("fill did not produce fresh TeaImage key: %+v", fillImgs)
	}
	// Stretch of the full 4:1 source preserves the blue left edge at (0, 0).
	if r, _, b, a := fillImgs[0].Image.At(0, 0).RGBA(); a != 0xffff || b <= r {
		t.Fatalf("fill top-left = (r=%d, b=%d, a=%d), want opaque blue edge", r, b, a)
	}

	// Verify end-to-end Sixel emission through Bubble Tea's renderer across fit transitions.
	var out sixelCaptureBuffer
	pm := &fitSixelProgModel{
		v: New(
			WithTerminalSession(session),
			WithTeaImages(true),
			WithWidth(20),
			WithHeight(16),
			WithPoster(src),
		),
		out:      &out,
		deadline: time.Now().Add(10 * time.Second),
	}
	defer pm.v.Close()
	p := tea.NewProgram(pm,
		tea.WithInput(nil),
		tea.WithOutput(&out),
		tea.WithWindowSize(40, 24),
		tea.WithColorProfile(colorprofile.TrueColor),
		tea.WithImageProtocol(tea.ImageProtocolSixel),
		tea.WithoutSignalHandler(),
	)
	if _, err := p.Run(); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(out.String(), "\x1bP0;1q")
	if len(parts)-1 != 3 {
		t.Fatalf("sixel frame count = %d, want 3 (contain, cover, fill)", len(parts)-1)
	}
	var frames []image.Image
	for i := 1; i < len(parts); i++ {
		body, _, ok := strings.Cut(parts[i], "\x1b\\")
		if !ok {
			t.Fatalf("unterminated sixel frame #%d", i)
		}
		var dec sixel.Decoder
		decoded, err := dec.Decode(strings.NewReader(body))
		if err != nil {
			t.Fatalf("decode sixel #%d: %v", i, err)
		}
		frames = append(frames, decoded)
	}
	if _, _, _, a := frames[0].At(0, 0).RGBA(); a != 0 {
		t.Fatalf("sixel contain top-left alpha = %d, want 0", a)
	}
	if r, _, b, a := frames[1].At(0, 0).RGBA(); a == 0 || r <= b {
		t.Fatalf("sixel cover top-left = (r=%d, b=%d, a=%d), want opaque red", r, b, a)
	}
	if r, _, b, a := frames[2].At(0, 0).RGBA(); a == 0 || b <= r {
		t.Fatalf("sixel fill top-left = (r=%d, b=%d, a=%d), want opaque blue", r, b, a)
	}
}

type sixelCaptureBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *sixelCaptureBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *sixelCaptureBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *sixelCaptureBuffer) completedSixelFrames() int {
	raw := b.String()
	parts := strings.Split(raw, "\x1bP0;1q")
	done := 0
	for i := 1; i < len(parts); i++ {
		if strings.Contains(parts[i], "\x1b\\") {
			done++
		}
	}
	return done
}

type fitSixelPollMsg struct{}

type fitSixelProgModel struct {
	v        *Model
	out      *sixelCaptureBuffer
	stage    int
	deadline time.Time
}

func pollSixelStep() tea.Cmd {
	return tea.Tick(10*time.Millisecond, func(time.Time) tea.Msg { return fitSixelPollMsg{} })
}

func (m *fitSixelProgModel) Init() tea.Cmd {
	return tea.Batch(m.v.Init(), pollSixelStep())
}

func (m *fitSixelProgModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, ok := msg.(fitSixelPollMsg); ok {
		if time.Now().After(m.deadline) {
			return m, tea.Sequence(m.v.Close(), tea.Quit)
		}
		count := m.out.completedSixelFrames()
		switch {
		case m.stage == 0 && count >= 1:
			m.stage = 1
			return m, tea.Batch(m.v.SetFit(FitCover), pollSixelStep())
		case m.stage == 1 && count >= 2:
			m.stage = 2
			return m, tea.Batch(m.v.SetFit(FitFill), pollSixelStep())
		case m.stage == 2 && count >= 3:
			m.stage = 3
			return m, tea.Sequence(m.v.Close(), tea.Quit)
		default:
			return m, pollSixelStep()
		}
	}
	return m, m.v.Update(msg)
}

func (m *fitSixelProgModel) View() tea.View {
	v := tea.NewView(m.v.View())
	v.Images = m.v.TeaImages()
	v.AltScreen = true
	return v
}

func collectLeafCmds(cmd tea.Cmd) []tea.Cmd {
	if cmd == nil {
		return nil
	}
	return []tea.Cmd{func() tea.Msg {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			var wg sync.WaitGroup
			for _, sub := range batch {
				if sub == nil {
					continue
				}
				wg.Add(1)
				go func(c tea.Cmd) {
					defer wg.Done()
					for _, leaf := range collectLeafCmds(c) {
						_ = leaf()
					}
				}(sub)
			}
			wg.Wait()
			return nil
		}
		return msg
	}}
}

func TestTeaImagesShutdownConcurrentWithCommands(t *testing.T) {
	if Capabilities().DOM {
		t.Skip("native terminal image protocols do not apply to DOM backend")
	}
	for i := range 64 {
		session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
			Kitty:        ntpicture.KittyCapabilityUnsupported,
			SharedMemory: ntpicture.KittyCapabilityUnsupported,
		})
		m := New(WithTerminalSession(session), WithTeaImages(true), WithWidth(10), WithHeight(5))
		initCmd := m.Init()
		modeCmd := m.SetRenderMode(RenderRaster)
		autoCmd := m.SetRenderMode(RenderAuto)

		var wg sync.WaitGroup
		for _, c := range []tea.Cmd{initCmd, modeCmd, autoCmd} {
			for _, leaf := range collectLeafCmds(c) {
				wg.Add(1)
				go func(fn tea.Cmd) {
					defer wg.Done()
					_ = fn()
				}(leaf)
			}
		}
		var closeCmd tea.Cmd
		if i%2 == 0 {
			closeCmd = m.Shutdown()
		} else {
			closeCmd = m.Keep()
		}
		for _, leaf := range collectLeafCmds(closeCmd) {
			_ = leaf()
		}
		wg.Wait()
		session.Close()
	}
}
