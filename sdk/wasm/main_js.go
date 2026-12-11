// Command gx-wasm serves the embedded ACP core over JavaScript Web Streams.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"syscall/js"

	"gx/internal/attachment"
	"gx/sdk"
)

type transport struct{ host js.Value }

func await(promise js.Value) (js.Value, error) {
	type settlement struct {
		value js.Value
		err   error
	}
	done := make(chan settlement, 1)
	resolve := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- settlement{value: args[0]}
		return nil
	})
	reject := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- settlement{err: errors.New(js.Global().Get("String").Invoke(args[0]).String())}
		return nil
	})
	defer resolve.Release()
	defer reject.Release()
	promise.Call("then", resolve, reject)
	result := <-done
	return result.value, result.err
}

func (t transport) Read(p []byte) (int, error) {
	data, err := await(t.host.Call("read", len(p)))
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
	if _, err := await(t.host.Call("write", data)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (t transport) readImage(name string) ([]byte, error) {
	data, err := await(t.host.Call("readImage", name))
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
	return http.DefaultTransport.RoundTrip(req)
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
		opts.InMemory = true
		opts.HTTPClient = &http.Client{Transport: browserTransport{}}
		stream := transport{host}
		if host.Get("readImage").Type() == js.TypeFunction {
			opts.ReadCheckpointImage = stream.readImage
		}
		err = sdk.ServeACP(context.Background(), stream, stream, opts)
	}
	if err != nil {
		host.Call("finish", err.Error())
	} else {
		host.Call("finish", js.Null())
	}
}
