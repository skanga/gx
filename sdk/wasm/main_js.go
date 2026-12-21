// Command gx-wasm serves the embedded ACP core over JavaScript Web Streams.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sync"
	"syscall/js"

	"gx/internal/attachment"
	"gx/internal/wasmhost"
	"gx/sdk"
)

type transport struct{ host js.Value }

func (t transport) Read(p []byte) (int, error) {
	data, err := wasmhost.Await(t.host.Call("read", len(p)))
	if err != nil {
		return 0, err
	}
	if data.IsNull() {
		return 0, io.EOF
	}
	return js.CopyBytesToGo(p, data), nil
}

func (t transport) Write(p []byte) (int, error) {
	data := js.Global().Get("Uint8Array").New(len(p))
	js.CopyBytesToJS(data, p)
	if _, err := wasmhost.Await(t.host.Call("write", data)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (t transport) readImage(name string) ([]byte, error) {
	data, err := wasmhost.Await(t.host.Call("readImage", name))
	if err != nil || data.IsNull() {
		return nil, err
	}
	if data.Length() > attachment.MaxImageBytes {
		return nil, errors.New("host image exceeds size limit")
	}
	pixels := make([]byte, data.Length())
	js.CopyBytesToGo(pixels, data)
	return pixels, nil
}

// Browser fetch owns connection establishment. Keep the Go provider from
// installing a native socket dialer and let fetch enforce redirect rejection.
type browserTransport struct{}

func (browserTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("js.fetch:redirect", "error")
	req.Header.Set("js.fetch:credentials", "omit")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// The Go Fetch transport watches the context until headers arrive. A stalled
	// SSE body also needs its browser reader cancelled when the turn ends.
	closeBody := sync.OnceValue(resp.Body.Close)
	stop := context.AfterFunc(req.Context(), func() { closeBody() })
	resp.Body = &browserBody{Reader: resp.Body, stop: stop, closeBody: closeBody}
	return resp, nil
}

type browserBody struct {
	io.Reader
	stop      func() bool
	closeBody func() error
}

func (b *browserBody) Close() error {
	b.stop()
	return b.closeBody()
}

func main() {
	if len(os.Args) != 2 {
		return
	}
	host := js.Global().Get(os.Args[1])
	if host.IsUndefined() {
		return
	}
	var opts sdk.Options
	err := json.Unmarshal([]byte(host.Get("config").String()), &opts)
	if err == nil {
		opts.HTTPClient = &http.Client{Transport: browserTransport{}}
		if host.Get("fetchResponse").Type() == js.TypeFunction {
			opts.HTTPClient.Transport = hostTransport{host}
		}
		stream := transport{host}
		if host.Get("readImage").Type() == js.TypeFunction {
			opts.ReadCheckpointImage = stream.readImage
		}
		err = run(stream, opts)
	}
	if err != nil {
		host.Call("finish", err.Error())
	} else {
		host.Call("finish", js.Null())
	}
}
