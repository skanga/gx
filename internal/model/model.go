// Package model contains the provider-independent conversation and tool types.
package model

import "slices"

type Message struct {
	Role       string
	Content    string
	ToolCallID string
	Calls      []Call
	Codex      *CodexReplay `json:",omitempty"`
}

// CodexReplay carries opaque reasoning only between turns on the same endpoint and model.
type CodexReplay struct {
	EndpointHash, Model string
	Items               []ReasoningItem
}
type ReasoningItem struct {
	ID        string             `json:"id,omitempty"`
	Encrypted string             `json:"encrypted_content"`
	Summary   []ReasoningSummary `json:"summary"`
}
type ReasoningSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Clone copies the mutable parts of a message before it crosses the session boundary.
func (m Message) Clone() Message {
	m.Calls = slices.Clone(m.Calls)
	if m.Codex != nil {
		replay := *m.Codex
		replay.Items = slices.Clone(replay.Items)
		for i := range replay.Items {
			replay.Items[i].Summary = slices.Clone(replay.Items[i].Summary)
		}
		m.Codex = &replay
	}
	return m
}

type Call struct{ ID, Name, Arguments string }
type Tool struct {
	Name, Description string
	Parameters        map[string]any
}
type Edit struct {
	Path, Before, After string
	Created             bool
}
