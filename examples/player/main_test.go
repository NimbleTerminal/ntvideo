package main

import (
	"bytes"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"image"
	"image/color"
	"math"
	"nimbleterminal.dev/ntpicture"
	"nimbleterminal.dev/ntvideo"
	"reflect"
	"strings"
	"testing"
)

func TestExpandAndResize(t *testing.T) {
	m := &model{v: ntvideo.New(ntvideo.WithScrubber(true))}
	defer m.v.Close()
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	if b := m.v.Bounds(); b.Cols != 60 || b.Rows != 20 {
		t.Fatal(b)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if b := m.v.Bounds(); b.Cols != 98 || b.Rows != 32 || b.Y != 3 || b.X != 1 {
		t.Fatal(b)
	}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 25})
	if b := m.v.Bounds(); b.Cols != 78 || b.Rows != 17 {
		t.Fatal(b)
	}
	m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if m.v.Fit() != ntvideo.FitCover || m.v.Bounds().Cols != 78 {
		t.Fatal("fit changed layout")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if b := m.v.Bounds(); b.Cols != 60 || b.Rows != 17 {
		t.Fatal(b)
	}
}

func TestControlHitAreasAndVolume(t *testing.T) {
	m := &model{v: ntvideo.New(ntvideo.WithScrubber(true)), expanded: true}
	defer m.v.Close()
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	click := func(action string) {
		t.Helper()
		_, _, hits := m.controlRows()
		for _, h := range hits {
			if h.action == action {
				m.Update(tea.MouseClickMsg{X: h.x, Y: h.y, Button: tea.MouseLeft})
				return
			}
		}
		t.Fatal("missing control", action)
	}
	click("quieter")
	click("quieter")
	if math.Abs(m.volumeValue()-0.8) > 0.001 {
		t.Fatal(m.volumeValue())
	}
	click("louder")
	if math.Abs(m.volumeValue()-0.9) > 0.001 {
		t.Fatal(m.volumeValue())
	}
	click("mute")
	if !m.mutedValue() {
		t.Fatal("mute click ignored")
	}
	click("mute")
	if m.mutedValue() {
		t.Fatal("unmute click ignored")
	}
	_, _, hits := m.controlRows()
	for _, h := range hits {
		if h.action == "volume" {
			m.Update(tea.MouseClickMsg{X: h.x, Y: h.y, Button: tea.MouseLeft})
			if m.volumeValue() != 0 {
				t.Fatal("slider start")
			}
			m.Update(tea.MouseMotionMsg{X: h.x + h.w + 10, Y: h.y, Button: tea.MouseLeft})
			if m.volumeValue() != 1 {
				t.Fatal("slider clamping")
			}
			m.Update(tea.MouseReleaseMsg{X: h.x + h.w - 1, Y: h.y, Button: tea.MouseLeft})
			if m.volumeDragging {
				t.Fatal("drag remained active")
			}
		}
	}
	click("fit")
	if m.v.Fit() != ntvideo.FitCover {
		t.Fatal("fit click ignored")
	}
	click("size")
	if m.expanded || m.v.Bounds().X <= 1 {
		t.Fatal("small player not centered")
	}
}
func TestPanelFitsWindowAndControls(t *testing.T) {
	for _, size := range [][2]int{{100, 40}, {62, 28}, {40, 16}, {28, 12}, {20, 8}} {
		m := &model{v: ntvideo.New(ntvideo.WithScrubber(true)), expanded: true}
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > size[1] {
			t.Fatal(size, len(lines))
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > size[0] {
				t.Fatal(size, ansi.StringWidth(line))
			}
		}
		_, _, hits := m.controlRows()
		for _, h := range hits {
			if h.y >= len(lines) || h.x+h.w > size[0] {
				t.Fatal("offscreen hit area", size, h)
			}
		}
		m.v.Close()
	}
}

func TestRenderKeyCyclesModesWithoutChangingLayout(t *testing.T) {
	m := &model{v: ntvideo.New()}
	defer m.v.Close()
	bounds := m.v.Bounds()
	for _, want := range []ntvideo.RenderMode{ntvideo.RenderGlyph, ntvideo.RenderRaster, ntvideo.RenderAuto} {
		m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
		if m.v.RenderMode() != want || m.v.Bounds() != bounds {
			t.Fatal("render key changed layout or selected wrong mode")
		}
	}
}

func solidPoster() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			img.SetRGBA(x, y, color.RGBA{R: 120, G: 180, B: 220, A: 255})
		}
	}
	return img
}

func driveModel(m *model, cmd tea.Cmd, depth int) {
	if cmd == nil || depth <= 0 {
		return
	}
	msg := cmd()
	if msg == nil {
		return
	}
	rv := reflect.ValueOf(msg)
	if rv.Kind() == reflect.Slice {
		for i := range rv.Len() {
			if sub, ok := rv.Index(i).Interface().(tea.Cmd); ok {
				driveModel(m, sub, depth)
			}
		}
		return
	}
	switch msg.(type) {
	case tea.RawMsg, ntvideo.EventMsg:
		return
	}
	if reflect.TypeOf(msg).Name() == "wakeMsg" {
		return
	}
	_, next := m.Update(msg)
	driveModel(m, next, depth-1)
}

func TestPlayerViewPopulatesTeaImagesWhenSupported(t *testing.T) {
	if ntvideo.Capabilities().DOM {
		t.Skip("browser player uses DOM video surface")
	}
	session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
		Kitty:         ntpicture.KittyCapabilityUnsupported,
		SharedMemory:  ntpicture.KittyCapabilityUnsupported,
		ImageProtocol: tea.ImageProtocolSixel,
	})
	defer session.Close()

	v := ntvideo.New(
		ntvideo.WithTerminalSession(session),
		ntvideo.WithTeaImages(true),
		ntvideo.WithScrubber(true),
		ntvideo.WithPoster(solidPoster()),
	)
	m := &model{v: v, expanded: true}
	defer m.v.Close()

	_, cmd := m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	driveModel(m, tea.Batch(m.Init(), cmd), 8)

	view := m.View()
	if len(view.Images) != 1 || m.v.Transport() != "sixel" {
		t.Fatalf("expected Sixel View.Images in player view, got transport=%q images=%+v", m.v.Transport(), view.Images)
	}
	// Opening the caption menu hides the video and omits View.Images.
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'C', Text: "C"})
	driveModel(m, cmd, 8)
	if len(m.View().Images) != 0 {
		t.Fatal("caption menu should not retain video overlay images")
	}
}

func TestParseRenderFlagProtocols(t *testing.T) {
	if ntvideo.Capabilities().DOM {
		t.Skip("native render flags do not apply to DOM backend")
	}
	if _, _, _, _, err := parseRenderFlag("bogus"); err == nil {
		t.Fatal("expected error for invalid -render flag")
	}
	for _, tc := range []struct {
		flag          string
		wantMode      ntvideo.RenderMode
		wantTransport string
		wantTeaImages int
		wantProgOpts  int
	}{
		{"glyph", ntvideo.RenderGlyph, "glyph", 0, 0},
		{"kitty", ntvideo.RenderRaster, "kitty/png", 0, 0},
		{"sixel", ntvideo.RenderRaster, "sixel", 1, 1},
		{"iterm2", ntvideo.RenderRaster, "iterm2", 1, 1},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			mode, teaImages, session, progOpts, err := parseRenderFlag(tc.flag)
			if err != nil {
				t.Fatal(err)
			}
			if session != nil {
				defer session.Close()
			}
			if mode != tc.wantMode || len(progOpts) != tc.wantProgOpts {
				t.Fatalf("parseRenderFlag(%q): mode=%v progOpts=%d", tc.flag, mode, len(progOpts))
			}
			opts := []ntvideo.Option{
				ntvideo.WithRenderMode(mode),
				ntvideo.WithTeaImages(teaImages),
				ntvideo.WithKittyMedium(ntpicture.KittyMediumDirect),
				ntvideo.WithScrubber(true),
				ntvideo.WithPoster(solidPoster()),
			}
			if session != nil {
				opts = append(opts, ntvideo.WithTerminalSession(session))
			}
			v := ntvideo.New(opts...)
			m := &model{v: v, expanded: true}
			defer m.v.Close()

			_, cmd := m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
			driveModel(m, tea.Batch(m.Init(), cmd), 8)

			if got := m.v.Transport(); got != tc.wantTransport {
				t.Fatalf("Transport() = %q, want %q", got, tc.wantTransport)
			}
			if got := len(m.View().Images); got != tc.wantTeaImages {
				t.Fatalf("len(View().Images) = %d, want %d", got, tc.wantTeaImages)
			}
		})
	}
}

func TestParsePlayerArgsPflagAndLegacySingleDash(t *testing.T) {
	// POSIX long, shorthand, interspersed positional arg, and comma-containing caption paths.
	got, err := parsePlayerArgs([]string{"clip.mp4", "--render", "sixel", "--caption-render=text", "--cue-events", "-c", "a,1.srt", "--captions", "b.vtt"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if got.source != "clip.mp4" || got.render != "sixel" || got.captionRender != "text" || !got.cueEvents || len(got.captions) != 2 || got.captions[0].Source != "a,1.srt" || got.captions[1].Source != "b.vtt" {
		t.Fatalf("unexpected POSIX parse result: %+v", got)
	}

	// Legacy single-dash long flags remain accepted.
	legacy, err := parsePlayerArgs([]string{"-render", "iterm2", "-caption-render", "text", "-cue-events", "-captions", "en.vtt", "movie.mp4"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.source != "movie.mp4" || legacy.render != "iterm2" || legacy.captionRender != "text" || !legacy.cueEvents || len(legacy.captions) != 1 || legacy.captions[0].Source != "en.vtt" {
		t.Fatalf("unexpected legacy single-dash parse result: %+v", legacy)
	}

	// --help and -help print usage and report help without an error.
	for _, h := range []string{"--help", "-h", "-help"} {
		var buf bytes.Buffer
		res, err := parsePlayerArgs([]string{h}, &buf)
		if err != nil || !res.help || !strings.Contains(buf.String(), "--render") {
			t.Fatalf("%s: res=%+v err=%v out=%q", h, res, err, buf.String())
		}
	}

	for _, bad := range [][]string{{"--unknown"}, {"--caption-render", "bogus"}, {"a.mp4", "b.mp4"}} {
		if _, err := parsePlayerArgs(bad, &bytes.Buffer{}); err == nil {
			t.Fatalf("expected error for %v", bad)
		}
	}
}

func TestOpenSourceResetsStateAndSanitizesDisplayName(t *testing.T) {
	if got := sanitizeDisplayName("C:\\clips\\\x1b[31mmy\r\n\u202evideo.mp4\x1b[0m"); got != "my  video.mp4" {
		t.Fatalf("sanitizeDisplayName = %q, want %q", got, "my  video.mp4")
	}
	if got := sanitizeDisplayName(".."); got != "Video" {
		t.Fatalf("sanitizeDisplayName(..) = %q, want Video", got)
	}

	m := &model{
		v:              ntvideo.New(ntvideo.WithScrubber(true)),
		expanded:       true,
		source:         "demo.mp4",
		captionMenu:    true,
		captionCursor:  2,
		lastCaption:    "1",
		desiredCaption: "1",
		captionPending: true,
		cueEvents:      true,
		cueCount:       7,
	}
	defer m.v.Close()
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	_ = m.v.SetVisible(false)

	// Empty URL is ignored.
	_, _ = m.Update(openSourceMsg{name: "ignored.mp4"})
	if m.source != "demo.mp4" || !m.captionMenu || m.cueCount != 7 {
		t.Fatalf("empty openSourceMsg mutated state: %+v", m)
	}

	_, cmd := m.Update(openSourceMsg{url: "blob:https://example.test/id", name: "local\nclip.mp4"})
	driveModel(m, cmd, 4)
	if m.source != "local\nclip.mp4" || m.captionMenu || m.captionPending || m.lastCaption != "" || m.desiredCaption != "" || m.cueCount != 0 {
		t.Fatalf("openSourceMsg did not reset state: %+v", m)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "local clip.mp4") {
		t.Fatalf("View did not display sanitized opened filename: %q", ansi.Strip(m.View().Content))
	}
}
