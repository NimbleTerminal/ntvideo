package ntvideo

import (
	"image"
	"image/color"
	"slices"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

var _ uv.Drawable = (*Model)(nil)

// TeaImages returns the Bubble Tea overlay descriptors for tea.View.Images when
// WithTeaImages(true) is enabled and Sixel or iTerm2 graphics are active,
// positioned at the widget's configured Bounds origin (X, Y). Optional
// occluders (in view coordinates) cut non-overlapping Clip regions around
// higher-Z UI layers such as modal dialogs; built-in plain terminal captions
// are clipped automatically.
//
// In Kitty, half-block glyph, and browser DOM modes, TeaImages returns nil.
func (m *Model) TeaImages(occluders ...image.Rectangle) []tea.Image {
	if m == nil {
		return nil
	}
	return m.TeaImagesAt(m.cfg.bounds.X, m.cfg.bounds.Y, occluders...)
}

// TeaImagesAt returns the Bubble Tea overlay descriptors for tea.View.Images
// positioned so the widget's top-left cell starts at (x, y) in view coordinates.
// See TeaImages.
func (m *Model) TeaImagesAt(x, y int, occluders ...image.Rectangle) []tea.Image {
	if m == nil || m.dom || (!m.visible && !m.kept) {
		return nil
	}
	r := mediaBounds(m.cfg)
	if r.Cols <= 0 || r.Rows <= 0 {
		return nil
	}
	all := occluders
	if m.CaptionRenderMode() == CaptionRenderPlain {
		if spans := captionOverlaySpans(m.status.CaptionText, r.Cols, r.Rows); len(spans) > 0 {
			all = make([]image.Rectangle, 0, len(occluders)+len(spans))
			all = append(all, occluders...)
			for _, sp := range spans {
				all = append(all, image.Rect(x+sp.x, y+sp.y, x+sp.x+sp.width, y+sp.y+1))
			}
		}
	} else {
		all = slices.Clone(occluders)
	}
	return m.pic.TeaImages(x, y, all...)
}

// Draw renders the widget's cell view directly onto scr within area,
// implementing [uv.Drawable] for cell-buffer compositors such as lipgloss.Canvas
// while preserving destination cell background colors.
func (m *Model) Draw(scr uv.Screen, area uv.Rectangle) {
	if m == nil || scr == nil || area.Empty() {
		return
	}
	clip := area.Intersect(scr.Bounds())
	if clip.Empty() {
		return
	}
	bounds := m.cfg.bounds
	if bounds.Cols <= 0 || bounds.Rows <= 0 {
		return
	}

	r := mediaBounds(m.cfg)
	if r.Cols > 0 && r.Rows > 0 {
		mediaRect := uv.Rect(area.Min.X, area.Min.Y, r.Cols, r.Rows).Intersect(area)
		mediaClip := mediaRect.Intersect(clip)
		if !mediaClip.Empty() {
			if (m.visible || m.kept) && !m.dom {
				if _, ok := m.pic.DisplayedMode(); ok {
					m.pic.Draw(scr, mediaRect)
					if m.CaptionRenderMode() == CaptionRenderPlain {
						drawCaptionSpans(scr, area.Min.X, area.Min.Y, mediaClip, captionOverlaySpans(m.status.CaptionText, r.Cols, r.Rows))
					}
				} else {
					drawBlankCells(scr, mediaClip)
					if m.visible {
						drawASCIIString(scr, area.Min.X, area.Min.Y, mediaClip, m.placeholderLabel(r.Cols))
					}
				}
			} else {
				drawBlankCells(scr, mediaClip)
			}
		}
	}

	if m.cfg.scrubber {
		scrubY := area.Min.Y + r.Rows
		scrubClip := uv.Rect(area.Min.X, scrubY, bounds.Cols, 1).Intersect(clip)
		if !scrubClip.Empty() {
			drawASCIIString(scr, area.Min.X, scrubY, scrubClip, m.scrubberView())
		}
	}
}

func screenCellBg(scr uv.Screen, x, y int) color.Color {
	if c := scr.CellAt(x, y); c != nil {
		return c.Style.Bg
	}
	return nil
}

func drawBlankCells(scr uv.Screen, clip uv.Rectangle) {
	for y := clip.Min.Y; y < clip.Max.Y; y++ {
		for x := clip.Min.X; x < clip.Max.X; x++ {
			scr.SetCell(x, y, &uv.Cell{
				Content: " ",
				Width:   1,
				Style:   uv.Style{Bg: screenCellBg(scr, x, y)},
			})
		}
	}
}

func drawASCIIString(scr uv.Screen, baseX, y int, clip uv.Rectangle, s string) {
	if y < clip.Min.Y || y >= clip.Max.Y {
		return
	}
	for x := clip.Min.X; x < clip.Max.X; x++ {
		idx := x - baseX
		ch := " "
		if idx >= 0 && idx < len(s) {
			ch = s[idx : idx+1]
		}
		scr.SetCell(x, y, &uv.Cell{
			Content: ch,
			Width:   1,
			Style:   uv.Style{Bg: screenCellBg(scr, x, y)},
		})
	}
}

func drawCaptionSpans(scr uv.Screen, baseX, baseY int, clip uv.Rectangle, spans []captionSpan) {
	if len(spans) == 0 {
		return
	}
	st := uv.Style{Fg: ansi.BrightWhite, Bg: ansi.Black}
	for _, sp := range spans {
		y := baseY + sp.y
		if y < clip.Min.Y || y >= clip.Max.Y {
			continue
		}
		x := baseX + sp.x
		rem := sp.text
		for len(rem) > 0 {
			cluster, w := ansi.FirstGraphemeCluster(rem, ansi.GraphemeWidth)
			if len(cluster) == 0 {
				break
			}
			rem = rem[len(cluster):]
			if w < 1 {
				continue
			}
			if x >= clip.Min.X && x+w <= clip.Max.X {
				scr.SetCell(x, y, &uv.Cell{
					Content: cluster,
					Width:   w,
					Style:   st,
				})
			} else if x < clip.Max.X && x+w > clip.Min.X {
				for fillX := max(x, clip.Min.X); fillX < min(x+w, clip.Max.X); fillX++ {
					scr.SetCell(fillX, y, &uv.Cell{
						Content: " ",
						Width:   1,
						Style:   st,
					})
				}
			}
			x += w
			if x >= clip.Max.X {
				break
			}
		}
	}
}
