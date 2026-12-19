package terminal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/session"
)

func TestHostWaitTakesPriorityOverUnseenCompletions(t *testing.T) {
	h := &instanceHost{}
	for range 3 {
		h.rows = append(h.rows, &terminalInstance{host: h, notice: make(chan struct{}, 1)})
	}
	first, second, third := h.rows[0], h.rows[1], h.rows[2]
	h.focus(first)
	screen := Terminal{instance: first, Agent: &agent.Agent{Session: session.NewEphemeral(t.TempDir())}}
	second.reportActivity("second", false, 0, nil, nil, nil)
	third.reportActivity("third", false, 0, nil, nil, nil)
	second.reportActivity("second", false, 1, nil, nil, nil)
	third.reportActivity("third", false, 1, nil, nil, nil)
	check := func(text string, attention bool) {
		t.Helper()
		note := screen.hiddenActivity("")
		if note.Text != text || note.NeedsAttention != attention {
			t.Fatalf("got %+v, want %q (attention=%v)", note, text, attention)
		}
	}
	check("gx 2 and 1 more finished", false)
	// A provider pause asks the user to continue without an approval or question menu.
	second.reportActivity("second", false, 1, nil, &question{ctx: context.Background()}, nil)
	check("gx 2 needs you", true)
	second.reportActivity("second", false, 2, nil, nil, nil)
	check("gx 2 and 1 more finished", false)
	h.focus(second)
	h.focus(first)
	check("gx 3 finished", false)
	h.focus(third)
	h.focus(first)
	check("", false)
}

func TestPartialInstanceStartup(t *testing.T) {
	var output strings.Builder
	calls := 0
	launch := func() error {
		calls++
		if calls == 2 {
			return errors.New("profile unavailable")
		}
		return nil
	}
	fillInstances(&output, 2, 1, launch)
	if calls != 0 {
		t.Fatal("started extra instance beyond restored group")
	}
	fillInstances(&output, 2, 5, launch)
	if calls != 2 || output.String() != "Started 3 of 5 gx instances: profile unavailable\r\n" {
		t.Fatal(calls, output.String())
	}
}

func TestRelaunchPreservesWaitingParentAndSelectedInstance(t *testing.T) {
	parent, err := session.Open(t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child, err := parent.OpenChild("helper")
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if err := parent.BeginChildPrompt(session.ChildTask{ChildID: child.ID(), Agent: "helper", WorkID: "open", UserStarted: true}); err != nil {
		t.Fatal(err)
	}
	h := &instanceHost{}
	wait := make(chan struct{})
	h.restartWaiting.Store(&wait)
	first, second := &terminalInstance{host: h}, &terminalInstance{host: h}
	first.root.Store(parent)
	first.heldForUpdate.Store(child.ID(), &wait)
	second.root.Store(session.NewEphemeral(t.TempDir()))
	h.rows = []*terminalInstance{first, second}
	h.active = second
	var request RelaunchRequest
	h.saveRelaunch(&request)
	if request.Selected != 1 || len(request.Members) != 2 || request.Members[0].ID != parent.ID() || len(request.Continuing) != 1 || request.Continuing[0] != parent.ID() {
		t.Fatalf("lost delegated work or foreground selection: %+v", request)
	}
}
