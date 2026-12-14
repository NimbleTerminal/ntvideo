//go:build !js

package main

import (
	tea "charm.land/bubbletea/v2"
	"nimbleterminal.dev/ntvideo"
)

func reportCue(ntvideo.CaptionCueMsg) {} // Native demo reports the count in its header.

func requestFileOpen() tea.Cmd { return nil }

func run(m tea.Model, opts ...tea.ProgramOption) error {
	_, err := tea.NewProgram(m, opts...).Run()
	return err
}
