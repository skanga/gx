//go:build gxnode && (darwin || linux) && cgo

package main

/*
#cgo darwin LDFLAGS: -Wl,-undefined,dynamic_lookup
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
	"gx/internal/attachment"
	"gx/sdk"
)

//export gxStartCore
func gxStartCore(raw *C.char, descriptors *C.int) C.int {
	var config struct {
		CustomProvider                                                                      json.RawMessage
		Effort                                                                              string
		Fast, Ultrafast                                                                     *bool
		Workspace, StateDir, Provider, Model, BaseURL, APIKey, SystemPrompt, PermissionMode string
		CheckpointImageReader, HostFetch, HostAuthorizedCustom                              bool
		HostInstructions                                                                    *string
	}
	if err := json.Unmarshal([]byte(C.GoString(raw)), &config); err != nil || config.Workspace == "" || config.StateDir == "" {
		return -1
	}
	// Node and Go own opposite ends of each nonblocking channel.
	// Image reads and host fetch each use a separate request/reply pair.
	count := 2
	if config.CheckpointImageReader {
		count = 4
	}
	if config.HostFetch {
		count += 2
	}
	var files []*os.File
	fds := unsafe.Slice(descriptors, count)
	for i := 0; i < count; i++ {
		pair, err := openCoreChannel()
		if err != nil {
			for j, f := range files {
				f.Close()
				unix.Close(int(fds[j]))
			}
			return -1
		}
		nodeEnd := i % 2 // node reads core output and writes core input
		fds[i] = C.int(pair[nodeEnd])
		files = append(files, os.NewFile(uintptr(pair[1-nodeEnd]), "gx-node-pipe"))
	}
	opts := sdk.Options{Workspace: config.Workspace, StateDir: config.StateDir, Provider: config.Provider, CustomProvider: config.CustomProvider, Model: config.Model, Effort: config.Effort, Fast: config.Fast, Ultrafast: config.Ultrafast, BaseURL: config.BaseURL, APIKey: config.APIKey, SystemPrompt: config.SystemPrompt, HostInstructions: config.HostInstructions, PermissionMode: config.PermissionMode}
	if config.CheckpointImageReader {
		opts.ReadCheckpointImage = func(digest string) ([]byte, error) { return readHostImage(files[2], files[3], digest) }
	}
	if config.HostFetch {
		opts.HostAuthorizedCustom = config.HostAuthorizedCustom
		opts.HTTPClient = &http.Client{Transport: newFetchTransport(files[count-2], files[count-1]), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	go func() {
		defer func() {
			for _, f := range files {
				f.Close()
			}
		}()
		_ = sdk.ServeACP(context.Background(), files[1], files[0], opts)
	}()
	return C.int(count)
}

// The host replies to each digest with a signed little-endian length and
// payload. A positive length carries image bytes and a negative length an error.
func readHostImage(query io.Writer, reply io.Reader, digest string) ([]byte, error) {
	if _, err := io.WriteString(query, digest+"\n"); err != nil {
		return nil, err
	}
	var header [4]byte
	if _, err := io.ReadFull(reply, header[:]); err != nil {
		return nil, err
	}
	n := int32(binary.LittleEndian.Uint32(header[:]))
	if n == -4097 { // Present, empty byte array.
		return []byte{}, nil
	}
	if n < 0 {
		if n < -4096 {
			return nil, errors.New("invalid host image error")
		}
		message := make([]byte, -n)
		if _, err := io.ReadFull(reply, message); err != nil {
			return nil, err
		}
		return nil, errors.New(string(message))
	}
	if n == 0 {
		return nil, nil
	}
	if n > attachment.MaxImageBytes {
		return nil, errors.New("host image exceeds size limit")
	}
	data := make([]byte, n)
	_, err := io.ReadFull(reply, data)
	return data, err
}

func main() {}
