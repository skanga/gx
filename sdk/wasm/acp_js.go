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
