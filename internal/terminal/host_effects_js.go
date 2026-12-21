package terminal

import (
	"context"
	"os"
	"syscall/js"

	"gx/internal/wasmhost"
)

// Each Go instance receives its own host key in argv. Composer selections and
// slash commands share the same clipboard, including in concurrent terminals.
func terminalHostEffect(ctx context.Context, method, value string) bool {
	if ctx.Err() != nil || len(os.Args) != 2 {
		return false
	}
	runtime := js.Global().Get(os.Args[1])
	if runtime.Type() != js.TypeObject {
		return false
	}
	if runtime.Get("terminalEffect").Type() != js.TypeFunction {
		return false
	}
	var signal js.Value
	if ctx.Done() != nil {
		controller := js.Global().Get("AbortController").New()
		signal = controller.Get("signal")
		stop := context.AfterFunc(ctx, func() { controller.Call("abort") })
		defer stop()
	}
	result, err := wasmhost.Await(runtime.Call("terminalEffect", method, value, signal))
	return err == nil && result.Type() == js.TypeBoolean && result.Bool()
}

func writeClipboard(value string) bool {
	return terminalHostEffect(context.Background(), "copy", value)
}
func openExternalURL(ctx context.Context, url string) bool {
	return terminalHostEffect(ctx, "openUrl", url)
}
