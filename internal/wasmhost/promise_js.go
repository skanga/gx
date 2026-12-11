// Package wasmhost connects Go WebAssembly instances to their JavaScript host.
package wasmhost

import (
	"errors"
	"syscall/js"
)

func Await(promise js.Value) (js.Value, error) {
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
