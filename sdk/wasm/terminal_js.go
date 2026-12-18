//go:build gx_terminal

package main

import (
	"errors"
	"io"
	"syscall/js"

	"gx/sdk"
)

func run(s transport, opts sdk.Options) error {
	host := s.host.Get("terminal")
	if host.Type() != js.TypeObject {
		return errors.New("terminal host required")
	}
	resized := make(chan struct{}, 1)
	resize := js.FuncOf(func(js.Value, []js.Value) any {
		select {
		case resized <- struct{}{}:
		default:
		}
		return nil
	})
	defer resize.Release()
	host.Set("notifyResize", resize)
	defer host.Set("notifyResize", js.Undefined())
	size := func() (int, int) { return max(1, host.Get("cols").Int()), max(1, host.Get("rows").Int()) }
	r, w := io.Pipe()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, err := io.Copy(w, s)
		w.CloseWithError(err)
	}()
	// A host with descriptor locks can safely retain sessions in the profile.
	opts.InMemory = js.Global().Get("fs").Get("gxTryLock").Type() != js.TypeFunction
	err := sdk.RunTerminal(r, s, opts, size, resized, func() { host.Call("ready") })
	r.Close()
	host.Call("endInput")
	<-copied
	return err
}

// Identify the build to SDK hosts without starting a session.
//
//go:wasmexport gx_terminal
func surfaceMarker() {}
