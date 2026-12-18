//go:build !gx_terminal

package main

import (
	"context"
	"errors"
	"gx/sdk"
)

func run(s transport, opts sdk.Options) error {
	if s.host.Get("terminal").Truthy() {
		return errors.New("createGxTerminal requires the gx_terminal WebAssembly build")
	}
	opts.InMemory = true
	return sdk.ServeACP(context.Background(), s, s, opts)
}

// Identify the build to SDK hosts without starting a session.
//
//go:wasmexport gx_acp
func surfaceMarker() {}
