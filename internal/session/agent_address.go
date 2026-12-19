package session

import (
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
const MaxOpenChildren = 256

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
	return sessionSubdir(root, id, "agents", create)
}

func sessionSubdir(root, id, name string, create bool) (string, error) {
	if !validID(id) {
		return "", ErrInvalidSessionID
	}
	dir, err := profileDir(root)
	if err != nil {
		return "", err
	}
	for _, part := range []string{"session-files", id, name} {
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

// OpenChildNames lists the currently open children in creation order.
func (s *Session) OpenChildNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return orderedChildren(s.state.Children, s.state.ChildOrder)
}

func ValidChildName(name string) bool { return name != "parent" && agentNamePattern.MatchString(name) }

// HasChild checks saved membership without opening or creating a child session.
func (s *Session) HasChild(name string) bool {
	return s.ChildID(name) != ""
}

// ChildID returns the current conversation at a child name.
func (s *Session) ChildID(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Children[name]
}

// ArchiveChild keeps the last transcript address readable after a close.
func (s *Session) ArchiveChild(name string) error {
	_, err := s.endListedWork(name, nil, "user_close", "", 0)
	return err
}

// ArchiveListedChild commits removal and the report owed for cancelled work
// together, so recovery cannot restart the work or lose the close notice.
func (s *Session) ArchiveListedChild(name string, work ChildWork, evidence string, unread int) (string, error) {
	return s.endListedWork(name, &work, "user_close", evidence, unread)
}

// StopListedChild retires the pending work and saves its report while keeping the conversation.
func (s *Session) StopListedChild(name string, work ChildWork, evidence string, unread int) (string, error) {
	return s.endListedWork(name, &work, "user_stop", evidence, unread)
}

// QuitListedChild keeps the fx wire cause so restored reports use the
// same vocabulary as imported sessions.
func (s *Session) QuitListedChild(name string, work ChildWork, evidence string, unread int) error {
	_, err := s.endListedWork(name, &work, "fx_quit", evidence, unread)
	return err
}

// InterruptListedChild retires work whose approval can no longer reach the editor.
func (s *Session) InterruptListedChild(name string, work ChildWork, evidence string, unread int) (string, error) {
	return s.endListedWork(name, &work, "interrupted", evidence, unread)
}

func (s *Session) endListedWork(name string, work *ChildWork, cause, evidence string, unread int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.state.Children[name]
	if !ok {
		return "", os.ErrNotExist
	}
	next := s.state
	archive := cause == "user_close"
	var report string
	if work != nil {
		var active ChildTask
		dropped := unread
		for _, task := range next.ChildTasks {
			if task.ChildID != id {
				continue
			}
			if active.WorkID == "" {
				active = task
			} else if !task.UserStarted {
				dropped++
			}
		}
		verb := "closed"
		if !archive {
			verb = "stopped"
		}
		if active.WorkID != "" {
			ended := active.Report("cancelled", evidence)
			ended.Cause, ended.Dropped = cause, dropped
			if cause == "interrupted" {
				ended.Outcome, ended.Cause = "interrupted", ""
				report = ended.Message(true)
			} else if active.ReportedThrough == 0 && work.reportsSuccess(active) {
				report = ended.Message(!archive)
			} else if dropped > 0 {
				ended.WorkID, ended.StartedBy = "", ""
				ended.Output = fmt.Sprintf("The user %s it, and %d of your messages waiting for it were dropped.", verb, dropped)
				if cause == "fx_quit" {
					ended.Output = fmt.Sprintf("gx quit, and %d of your messages waiting for it were dropped.", dropped)
				}
				report = ended.Message(false)
			}
		}
		if report != "" {
			next.ChildReports = append(slices.Clip(next.ChildReports), report)
		}
	}
	next.ChildTasks = slices.DeleteFunc(slices.Clone(next.ChildTasks), func(task ChildTask) bool { return task.ChildID == id })
	if !archive {
		return report, s.saveMetadata(next)
	}
	next.Children = maps.Clone(next.Children)
	delete(next.Children, name)
	next.ChildOrder = slices.DeleteFunc(slices.Clone(next.ChildOrder), func(n string) bool { return n == name })
	next.ClosedChildren = maps.Clone(next.ClosedChildren)
	if next.ClosedChildren == nil {
		next.ClosedChildren = map[string]string{}
	}
	next.ClosedChildren[name] = id
	if work != nil {
		next.UserClosedChildren = append(slices.Clip(next.UserClosedChildren), name)
	}
	if err := s.saveMetadata(next); err != nil {
		return "", err
	}
	if s.undo != nil {
		delete(s.undo.children, id)
	}
	return report, nil
}

func (s *Session) UserClosedChildNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.state.UserClosedChildren)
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
	if _, exists := s.state.Children[name]; !exists && len(s.state.Children) >= MaxOpenChildren {
		return nil, fmt.Errorf("This session already has %d open subagents, the most it holds. Close one you are done with, or send a message to one that exists.", MaxOpenChildren)
	}
	if s.memory {
		id, err := newSessionID()
		if err != nil {
			return nil, err
		}
		child := NewEphemeral(s.state.workspace())
		child.id = id
		if s.state.Children == nil {
			s.state.Children = make(map[string]string)
		}
		if s.memoryChildren == nil {
			s.memoryChildren = make(map[string]*Session)
		}
		s.memoryChildren[child.id] = child
		s.state.Children[name] = child.id
		s.state.ChildOrder = append(s.state.ChildOrder, name)
		delete(s.state.ClosedChildren, name)
		s.state.UserClosedChildren = slices.DeleteFunc(s.state.UserClosedChildren, func(n string) bool { return n == name })
		child.childDepth = s.childDepth + 1
		s.linkChildUndo(child)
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
			s.linkChildUndo(child)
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
		if _, ok := next.ClosedChildren[name]; ok {
			next.ClosedChildren = maps.Clone(next.ClosedChildren)
			delete(next.ClosedChildren, name)
			next.UserClosedChildren = slices.DeleteFunc(slices.Clone(next.UserClosedChildren), func(n string) bool { return n == name })
		}
		err = s.saveMetadata(next)
	}
	if err != nil {
		child.Close()
		return nil, err
	}
	child.childDepth = s.childDepth + 1
	s.linkChildUndo(child)
	return child, nil
}

func inspectAddress(root, repo, address string, tail int) (Detail, error) {
	// Keep the root, each allowed child, and one overflow component.
	parts := strings.SplitN(address, "/", maxChildDepth+2)
	id := parts[0]
	if !sessionIDPattern.MatchString(id) || id == "." || id == ".." || strings.EqualFold(id, "v2") {
		return Detail{}, ErrInvalidSessionID
	}
	for depth, name := range parts[1:] {
		if depth == maxChildDepth {
			return Detail{}, &AgentAddressError{"InvalidAgentAddress", address + " goes more than 4 agents deep"}
		}
		if name == "" {
			return Detail{}, &AgentAddressError{"InvalidAgentAddress", address + " has an empty agent name"}
		}
		if err := checkAgentName(name); err != nil {
			return Detail{}, err
		}
	}
	for i, name := range parts[1:] {
		state, err := readSnapshot(root, repo, id)
		if i == 0 && errors.Is(err, os.ErrNotExist) {
			return inspectFXAddress(root, parts, tail)
		}
		if err != nil {
			return Detail{}, err
		}
		child, found := state.Children[name]
		if !found {
			child, found = state.ClosedChildren[name]
		}
		if !found {
			note := "it has no agents"
			names := append(slices.Collect(maps.Keys(state.Children)), slices.Collect(maps.Keys(state.ClosedChildren))...)
			if len(names) > 0 {
				slices.Sort(names)
				note = "its agents: " + strings.Join(names, ", ")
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
