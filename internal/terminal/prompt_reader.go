package terminal

import (
	"bufio"
	"context"
	"io"
	"os"
	"strings"
	"sync"
)

// NewPromptReader shares one input stream between tool approvals and MCP prompts.
func NewPromptReader(source io.Reader) func(context.Context) (string, error) {
	if file, ok := source.(*os.File); ok {
		if read := terminalPromptReader(file, nil); read != nil {
			return read
		}
	}
	reader := bufio.NewReader(source)
	type result struct {
		line string
		err  error
	}
	var mu sync.Mutex
	var pending chan result
	return func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if pending != nil {
			// Discard a line already delivered while no prompt owned the stream.
			select {
			case <-pending:
				pending = nil
			default:
			}
		}
		if pending == nil {
			pending = make(chan result, 1)
			go func(out chan result) {
				line, err := reader.ReadString('\n')
				out <- result{line, err}
			}(pending)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case r := <-pending:
			pending = nil
			return trimPromptLine(r.line), r.err
		}
	}
}

func trimPromptLine(line string) string {
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
}
