package session

import (
	"cmp"
	"maps"
	"path/filepath"
	"slices"
)

// TraceOperation identifies the session that owns a call. Provider call IDs
// are only unique within a conversation.
type TraceOperation struct {
	Operation
	SubagentID      int
	SubagentSession string
}

type traceBranch struct {
	repo       string
	operations []Operation
	children   []string
	memory     map[string]*Session
}

func branchForTrace(state snapshot) traceBranch {
	branch := traceBranch{repo: state.workspace(), operations: state.Operations}
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] && validID(id) {
			seen[id] = true
			branch.children = append(branch.children, id)
		}
	}
	// Spawn receipts preserve earlier conversations when a name is reused.
	for _, op := range state.Operations {
		add(op.ChildSessionID)
	}
	for _, name := range orderedChildren(state.Children, state.ChildOrder) {
		add(state.Children[name])
	}
	for _, name := range slices.Sorted(maps.Keys(state.ClosedChildren)) {
		add(state.ClosedChildren[name])
	}
	return branch
}

func (s *Session) traceBranchLocked() traceBranch {
	branch := branchForTrace(s.state)
	branch.operations = s.cloneOperations()
	branch.memory = maps.Clone(s.memoryChildren)
	return branch
}

type TraceHistory struct {
	Operations          []TraceOperation
	UnavailableChildren int
	WebSearchStatuses   []string
}

// ToolTraceHistory reads saved children without acquiring their writer leases.
func (s *Session) ToolTraceHistory() TraceHistory {
	var ops []TraceOperation
	serial, missing := 0, 0
	var visit func(traceBranch, string, string, int, int)
	visit = func(branch traceBranch, root, id string, number, depth int) {
		for _, op := range branch.operations {
			op.Call.ProviderExecuted = op.providerExecuted()
			record := TraceOperation{Operation: op, SubagentID: number}
			if number != 0 {
				record.SubagentSession = id
			}
			ops = append(ops, record)
		}
		if len(branch.children) == 0 || depth >= maxChildDepth {
			return
		}
		var childRoot string
		if root != "" {
			var err error
			childRoot, err = childProfile(root, id, false)
			if err != nil {
				missing += len(branch.children)
				return
			}
		}
		for _, child := range branch.children {
			serial++
			var next traceBranch
			if mem := branch.memory[child]; mem != nil {
				mem.mu.Lock()
				next = mem.traceBranchLocked()
				mem.mu.Unlock()
			} else if childRoot != "" {
				state, err := readSnapshot(childRoot, branch.repo, child)
				if err != nil {
					missing++
					continue
				}
				next = branchForTrace(state)
			} else {
				missing++
				continue
			}
			visit(next, childRoot, child, serial, depth+1)
		}
	}
	root := ""
	if s.path != "" {
		root = filepath.Dir(filepath.Dir(filepath.Dir(s.path)))
	}
	s.mu.Lock()
	branch := s.traceBranchLocked()
	searches := traceProviderSearches(s.state)
	s.mu.Unlock()
	visit(branch, root, s.id, 0, 0)
	// The fx windows follow completion order across parallel workers.
	slices.SortStableFunc(ops, func(a, b TraceOperation) int { return cmp.Compare(a.FinishedAtMS, b.FinishedAtMS) })
	return TraceHistory{Operations: ops, UnavailableChildren: missing, WebSearchStatuses: searches}
}
