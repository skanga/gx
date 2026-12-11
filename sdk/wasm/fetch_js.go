package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"syscall/js"

	"gx/internal/wasmhost"
)

// hostTransport streams responses from the fetch callback for this instance.
type hostTransport struct{ host js.Value }

func (t hostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var payload js.Value
	if req.Body != nil {
		defer req.Body.Close()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		payload = js.Global().Get("Uint8Array").New(len(body))
		js.CopyBytesToJS(payload, body)
	}
	headers, err := json.Marshal(req.Header)
	if err != nil {
		return nil, err
	}
	controller := js.Global().Get("AbortController").New()
	stop := context.AfterFunc(req.Context(), func() { controller.Call("abort") })
	reply, err := wasmhost.Await(t.host.Call("fetchResponse", req.URL.String(), req.Method, string(headers), payload, controller.Get("signal")))
	if err != nil {
		stop()
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, err
	}
	stream := &hostResponseBody{reply: reply}
	stream.close = sync.OnceFunc(func() {
		stop()
		reply.Call("close")
	})
	responseHeaders := make(http.Header)
	var pairs [][2]string
	if err := json.Unmarshal([]byte(reply.Get("headers").String()), &pairs); err != nil {
		stream.Close()
		return nil, err
	}
	for _, pair := range pairs {
		responseHeaders.Add(pair[0], pair[1])
	}
	code := reply.Get("status").Int()
	length, err := strconv.ParseInt(responseHeaders.Get("Content-Length"), 10, 64)
	if err != nil {
		length = -1
	}
	// Fetch has already decoded content encodings; wire length describes the encoded body.
	decoded := responseHeaders.Get("Content-Encoding") != ""
	if decoded {
		responseHeaders.Del("Content-Encoding")
		responseHeaders.Del("Content-Length")
		length = -1
	}
	return &http.Response{
		Request: req, StatusCode: code, Status: fmt.Sprintf("%d %s", code, http.StatusText(code)),
		Header: responseHeaders, ContentLength: length, Uncompressed: decoded, Body: stream,
	}, nil
}

type hostResponseBody struct {
	reply js.Value
	close func()
}

func (b *hostResponseBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	part, err := wasmhost.Await(b.reply.Call("read", len(p)))
	if err != nil {
		return 0, err
	}
	if part.IsNull() {
		return 0, io.EOF
	}
	return js.CopyBytesToGo(p, part), nil
}

func (b *hostResponseBody) Close() error {
	b.close()
	return nil
}
