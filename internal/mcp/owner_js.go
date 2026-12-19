package mcp

import (
	"context"
	"errors"
)

func openShared(context.Context, string, string, *Server) (*connection, error) {
	return nil, errors.New("stdio MCP servers require an operating system process")
}
