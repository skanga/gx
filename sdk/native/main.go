//go:build gxnode && linux && cgo

package main

/*
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"encoding/json"
	"os"

	"golang.org/x/sys/unix"
	"gx/sdk"
)

//export gxStartCore
func gxStartCore(raw *C.char, outputFD *C.int) C.int {
	var config struct {
		Workspace, StateDir, Provider, Model, BaseURL, APIKey, SystemPrompt, PermissionMode string
	}
	if err := json.Unmarshal([]byte(C.GoString(raw)), &config); err != nil || config.Workspace == "" || config.StateDir == "" {
		return -1
	}
	var input, output [2]int
	if err := unix.Pipe2(input[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		return -1
	}
	if err := unix.Pipe2(output[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		unix.Close(input[0])
		unix.Close(input[1])
		return -1
	}
	reader := os.NewFile(uintptr(input[0]), "gx-acp-input")
	writer := os.NewFile(uintptr(output[1]), "gx-acp-output")
	opts := sdk.Options{Workspace: config.Workspace, StateDir: config.StateDir, Provider: config.Provider, Model: config.Model, BaseURL: config.BaseURL, APIKey: config.APIKey, SystemPrompt: config.SystemPrompt, PermissionMode: config.PermissionMode}
	go func() {
		defer reader.Close()
		defer writer.Close()
		_ = sdk.ServeACP(context.Background(), reader, writer, opts)
	}()
	*outputFD = C.int(output[0])
	return C.int(input[1])
}

func main() {}
