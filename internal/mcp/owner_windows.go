package mcp

import (
	"context"
	"errors"
)

func openShared(context.Context, string, string, *Server) (*connection, error) { return nil, nil }
func ServeOwner(string) error                                                  { return errors.New("MCP owner requires Unix sockets") }
