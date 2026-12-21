package terminal

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// NewPromptReader shares one input stream between tool approvals and MCP prompts.
func NewPromptReader(source io.Reader) func(context.Context) (string, error) {
	return NewLimitedPromptReader(source, 0)
}

// NewLimitedPromptReader bounds each input line before passing it to the prompt.
// A zero limit keeps the normal unbounded line reader.
func NewLimitedPromptReader(source io.Reader, limit int) func(context.Context) (string, error) {
	if file, ok := source.(*os.File); ok {
		if read := terminalPromptReader(file, nil, limit); read != nil {
			return read
		}
	}
	reader := bufio.NewReader(source)
	read := func() (string, error) { return reader.ReadString('\n') }
	if limit > 0 {
		reader = bufio.NewReaderSize(source, limit+2)
		read = func() (string, error) {
			raw, err := reader.ReadSlice('\n')
			if err == bufio.ErrBufferFull {
				return "", fmt.Errorf("input line exceeds %d bytes", limit)
			}
			line := trimPromptLine(string(raw))
			if len(line) > limit {
				return "", fmt.Errorf("input line exceeds %d bytes", limit)
			}
			return string(raw), err
		}
	}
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
				line, err := read()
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
