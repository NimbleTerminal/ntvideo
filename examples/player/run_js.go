//go:build js && wasm

package main

import (
	tea "charm.land/bubbletea/v2"
	"encoding/json"
	"nimbleterminal.dev/booba/wasm"
	"nimbleterminal.dev/ntvideo"
	"syscall/js"
)

func run(m tea.Model, opts ...tea.ProgramOption) error {
	p := wasm.NewProgram(m, opts...)
	loadFn := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) < 1 {
			return nil
		}
		url := args[0].String()
		name := ""
		if len(args) >= 2 {
			name = args[1].String()
		}
		go p.Send(openSourceMsg{url: url, name: name})
		return nil
	})
	defer loadFn.Release()
	js.Global().Set("ntvideo_load_source", loadFn)
	defer js.Global().Delete("ntvideo_load_source")
	_, err := p.Run()
	return err
}

func requestFileOpen() tea.Cmd {
	return func() tea.Msg {
		if fn := js.Global().Get("ntvideo_open_file"); fn.Type() == js.TypeFunction {
			fn.Invoke()
		}
		return nil
	}
}

func reportCue(event ntvideo.CaptionCueMsg) {
	data, _ := json.Marshal(event)
	js.Global().Get("console").Call("debug", "ntvideo cue "+string(data))
}
