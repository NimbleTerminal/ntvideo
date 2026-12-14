package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/pflag"
	"nimbleterminal.dev/ntpicture"
	"nimbleterminal.dev/ntvideo"
)

type model struct {
	v                                          *ntvideo.Model
	width, height                              int
	expanded                                   bool
	source                                     string
	volumeDragging, volumePending, mutePending bool
	desiredVolume                              float64
	desiredMuted                               bool
	captionMenu                                bool
	captionCursor                              int
	captionChoices                             []ntvideo.Track
	lastCaption, desiredCaption                string
	captionPending                             bool
	cueEvents                                  bool
	cueCount                                   int
}

type openSourceMsg struct {
	url  string
	name string
}

func (m *model) Init() tea.Cmd { return m.v.Init() }
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var layout tea.Cmd
	switch msg := msg.(type) {
	case openSourceMsg:
		if msg.url == "" {
			break
		}
		m.source = msg.name
		if m.source == "" {
			m.source = msg.url
		}
		m.captionChoices = nil
		m.captionCursor = 0
		m.lastCaption = ""
		m.desiredCaption = ""
		m.captionPending = false
		m.cueCount = 0
		if m.captionMenu {
			m.captionMenu = false
			layout = m.v.SetVisible(true)
		}
		m.v.Load(ntvideo.Source{URL: msg.url})
	case ntvideo.CaptionCueMsg:
		if msg.VideoID == m.v.ID() {
			m.cueCount++
			reportCue(msg)
		}
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		layout = m.layout()
	case tea.KeyPressMsg:
		if m.captionMenu && msg.String() != "q" && msg.String() != "ctrl+c" {
			layout = m.captionKey(msg.String())
			break
		}
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Sequence(m.v.Shutdown(), tea.Quit)
		case "space":
			layout = m.activate("play")
		case "enter":
			layout = m.activate("size")
		case "r":
			layout = m.activate("render")
		case "c":
			m.toggleCaptions()
		case "t":
			m.v.SetNativeCaptionOverlay(!m.v.NativeCaptionOverlay())
		case "C":
			layout = m.openCaptions()
		case "f":
			layout = m.activate("fit")
		case "o":
			layout = m.activate("open")
		case "left":
			layout = m.activate("back")
		case "right":
			layout = m.activate("forward")
		case "m":
			layout = m.activate("mute")
		case "+", "=":
			layout = m.activate("louder")
		case "-":
			layout = m.activate("quieter")
		}
	}
	mouse := m.mouse(msg)
	update := m.v.Update(msg)
	m.syncControls()
	return m, tea.Batch(layout, mouse, update)
}
func parseRenderFlag(value string) (ntvideo.RenderMode, bool, *ntpicture.TerminalSession, []tea.ProgramOption, error) {
	switch value {
	case "auto":
		return ntvideo.RenderAuto, true, nil, nil, nil
	case "glyph":
		return ntvideo.RenderGlyph, true, nil, nil, nil
	case "raster":
		return ntvideo.RenderRaster, true, nil, nil, nil
	case "kitty":
		session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
			Kitty:         ntpicture.KittyCapabilitySupported,
			ImageProtocol: tea.ImageProtocolHalfBlocks,
		})
		return ntvideo.RenderRaster, false, session, nil, nil
	case "sixel":
		session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
			Kitty:         ntpicture.KittyCapabilityUnsupported,
			ImageProtocol: tea.ImageProtocolSixel,
		})
		return ntvideo.RenderRaster, true, session, []tea.ProgramOption{tea.WithImageProtocol(tea.ImageProtocolSixel)}, nil
	case "iterm2":
		session := ntpicture.NewTerminalSession(ntpicture.TerminalOptions{
			Kitty:         ntpicture.KittyCapabilityUnsupported,
			ImageProtocol: tea.ImageProtocolITerm2,
		})
		return ntvideo.RenderRaster, true, session, []tea.ProgramOption{tea.WithImageProtocol(tea.ImageProtocolITerm2)}, nil
	default:
		return ntvideo.RenderAuto, false, nil, nil, fmt.Errorf("invalid -render: use auto, glyph, raster, kitty, sixel, or iterm2")
	}
}

type playerOptions struct {
	render        string
	captionRender string
	cueEvents     bool
	captions      []ntvideo.Caption
	source        string
	help          bool
}

// normalizeLegacyArgs rewrites single-dash long flags (-render, -captions, etc.)
// to --flag so existing invocations keep working alongside POSIX pflag syntax.
func normalizeLegacyArgs(fs *pflag.FlagSet, args []string) []string {
	out := make([]string, 0, len(args))
	expectsValue := false
	for i, arg := range args {
		if expectsValue {
			out = append(out, arg)
			expectsValue = false
			continue
		}
		if arg == "--" {
			out = append(out, args[i:]...)
			break
		}
		normalized := arg
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 2 {
			name, _, _ := strings.Cut(arg[1:], "=")
			if name == "help" || fs.Lookup(name) != nil {
				normalized = "-" + arg
			}
		}
		out = append(out, normalized)
		if rest, ok := strings.CutPrefix(normalized, "--"); ok {
			name, _, hasEq := strings.Cut(rest, "=")
			if !hasEq {
				if f := fs.Lookup(name); f != nil && f.NoOptDefVal == "" {
					expectsValue = true
				}
			}
		} else if strings.HasPrefix(normalized, "-") && len(normalized) == 2 {
			if f := fs.ShorthandLookup(normalized[1:]); f != nil && f.NoOptDefVal == "" {
				expectsValue = true
			}
		}
	}
	return out
}

func parsePlayerArgs(args []string, errOut io.Writer) (playerOptions, error) {
	fs := pflag.NewFlagSet("player", pflag.ContinueOnError)
	fs.SetOutput(errOut)
	render := fs.StringP("render", "r", "auto", "native rendering: auto, glyph, raster, kitty, sixel, or iterm2")
	captionRender := fs.String("caption-render", "backend", "native caption rendering: backend or text")
	cueEvents := fs.Bool("cue-events", false, "show caption cue event count (browser also logs events to the console)")
	captionSources := fs.StringArrayP("captions", "c", nil, "subtitle file or browser WebVTT URL (repeat for multiple tracks)")
	fs.Usage = func() {
		fmt.Fprintln(errOut, "usage: player [--render auto|glyph|raster|kitty|sixel|iterm2] [--caption-render backend|text] [--cue-events] [--captions subtitle] [video]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(normalizeLegacyArgs(fs, args)); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return playerOptions{help: true}, nil
		}
		return playerOptions{}, err
	}
	if *captionRender != "backend" && *captionRender != "text" {
		return playerOptions{}, fmt.Errorf("invalid --caption-render: use backend or text")
	}
	if fs.NArg() > 1 {
		return playerOptions{}, fmt.Errorf("usage: player [--render auto|glyph|raster|kitty|sixel|iterm2] [--caption-render backend|text] [--cue-events] [--captions subtitle] [video]")
	}
	source := "demo.mp4"
	if fs.NArg() > 0 {
		source = fs.Arg(0)
	}
	captions := make([]ntvideo.Caption, len(*captionSources))
	for i, src := range *captionSources {
		captions[i] = ntvideo.Caption{
			Source: src,
			Label:  fmt.Sprintf("Captions %d", i+1),
		}
	}
	return playerOptions{
		render:        *render,
		captionRender: *captionRender,
		cueEvents:     *cueEvents,
		captions:      captions,
		source:        source,
	}, nil
}

func main() {
	parsed, err := parsePlayerArgs(os.Args[1:], os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if parsed.help {
		return
	}
	mode, teaImages, session, programOpts, err := parseRenderFlag(parsed.render)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if session != nil {
		defer session.Close()
	}
	opts := []ntvideo.Option{
		ntvideo.WithCaptionEvents(parsed.cueEvents),
		ntvideo.WithNativeControls(false),
		ntvideo.WithNativeCaptionOverlay(parsed.captionRender == "text"),
		ntvideo.WithRenderMode(mode),
		ntvideo.WithTeaImages(teaImages),
		ntvideo.WithMedia(ntvideo.Source{URL: parsed.source, Captions: parsed.captions}),
		ntvideo.WithScrubber(true),
		ntvideo.WithWidth(60),
		ntvideo.WithHeight(20),
		ntvideo.WithDescription("Video demonstration"),
	}
	if session != nil {
		opts = append(opts, ntvideo.WithTerminalSession(session))
	}
	v := ntvideo.New(opts...)
	defer v.Close()
	v.Focus()
	m := &model{v: v, expanded: true, source: parsed.source, cueEvents: parsed.cueEvents}
	if err := run(m, programOpts...); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}
