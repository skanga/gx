package session

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const maxChildDepth = 4

var agentNamePattern = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,63}$")

type AgentAddressError struct {
	Code    string
	Message string
}

func (e *AgentAddressError) Error() string { return e.Message }

func checkAgentName(name string) error {
	if agentNamePattern.MatchString(name) {
		return nil
	}
	return &AgentAddressError{"InvalidAgentAddress", name + ` is not an agent name; agent names are lowercase letters, digits, "_", and "-", start with a letter or digit, and are at most 64 bytes`}
}

func childProfile(root, id string, create bool) (string, error) {
	dir, err := profileDir(root)
	if err != nil {
		return "", err
	}
	for _, part := range []string{"session-files", id, "agents"} {
		dir = filepath.Join(dir, part)
		if create {
			if _, err := ensureFilesDir(dir); err != nil {
				return "", err
			}
		} else {
			info, err := os.Lstat(dir)
			if err != nil {
				return "", err
			}
			if !info.IsDir() {
				return "", ErrUnsafeRecoveryPath
			}
		}
	}
	return dir, nil
}

// OpenChild opens the named conversation under this parent's writer lock.
// Its profile is private to the parent so a child ID cannot be resumed or
// listed as a top-level session.
func (s *Session) OpenChild(name string) (*Session, error) {
	if err := checkAgentName(name); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.childDepth >= maxChildDepth {
		return nil, errors.New("session goes more than 4 agents deep")
	}
	if s.memory {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return nil, err
		}
		child := NewEphemeral(s.state.workspace())
		child.id = hex.EncodeToString(id[:])
		child.childDepth = s.childDepth + 1
		return child, nil
	}
	if s.lock == nil {
		return nil, os.ErrClosed
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(s.path)))
	dir, err := childProfile(root, s.id, true)
	if err != nil {
		return nil, err
	}
	repo := s.state.workspace()
	if id, ok := s.state.Children[name]; ok {
		if !validID(id) {
			return nil, errors.New("invalid child session ID")
		}
		child, err := OpenID(dir, repo, id)
		if err == nil {
			child.childDepth = s.childDepth + 1
		}
		return child, err
	}
	child, err := Open(dir, repo, false)
	if err != nil {
		return nil, err
	}
	if err = child.saveMetadata(child.state); err == nil {
		next := s.state
		next.Children = maps.Clone(next.Children)
		if next.Children == nil {
			next.Children = map[string]string{}
		}
		next.ChildOrder = append(orderedChildren(next.Children, next.ChildOrder), name)
		next.Children[name] = child.id
		err = s.saveMetadata(next)
	}
	if err != nil {
		child.Close()
		return nil, err
	}
	child.childDepth = s.childDepth + 1
	return child, nil
}

func inspectAddress(root, repo, address string, tail int) (Detail, error) {
	parts := strings.Split(address, "/")
	id := parts[0]
	if !sessionIDPattern.MatchString(id) || id == "." || id == ".." || strings.EqualFold(id, "v2") {
		return Detail{}, ErrInvalidSessionID
	}
	if len(parts)-1 > maxChildDepth {
		return Detail{}, &AgentAddressError{"InvalidAgentAddress", address + " goes more than 4 agents deep"}
	}
	for _, name := range parts[1:] {
		if name == "" {
			return Detail{}, &AgentAddressError{"InvalidAgentAddress", address + " has an empty agent name"}
		}
		if err := checkAgentName(name); err != nil {
			return Detail{}, err
		}
	}
	for i, name := range parts[1:] {
		state, err := readSnapshot(root, repo, id)
		if err != nil {
			return Detail{}, err
		}
		child, found := state.Children[name]
		if !found {
			note := "it has no agents"
			if len(state.Children) > 0 {
				note = "its agents: " + strings.Join(slices.Sorted(maps.Keys(state.Children)), ", ")
			}
			return Detail{}, &AgentAddressError{"AgentNotFound", fmt.Sprintf("session %s has no agent named %s; %s", strings.Join(parts[:i+1], "/"), name, note)}
		}
		if !validID(child) {
			return Detail{}, errors.New("invalid child session ID")
		}
		root, err = childProfile(root, id, false)
		if err != nil {
			return Detail{}, err
		}
		id = child
	}
	detail, err := Inspect(root, repo, id, tail)
	detail.Address = address
	return detail, err
}
