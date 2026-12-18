package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

func TestMainCanWorkDuringDirectChildPrompt(t *testing.T) {
	for _, scenario := range []string{"stop reviewer", "stop lead with helper", "independent turn"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := newTestAgent(t, "ask")
			c, err := a.Session.OpenChild("reviewer")
			if err != nil {
				t.Fatal(err)
			}
			nested := scenario == "stop lead with helper"
			if nested {
				helper, err := c.OpenChild("helper")
				if err != nil {
					t.Fatal(err)
				}
				if err := helper.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			row := a.Session.AgentRoster()[0]
			if nested {
				row = row.Agents[0]
			}
			waiting, answered, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
				return turnFunc(func(ctx context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
					if msgs[len(msgs)-1].Content != "Direct child request." {
						return model.Message{}, errors.New("unexpected child input")
					}
					close(waiting)
					select {
					case <-ctx.Done():
						return model.Message{}, ctx.Err()
					case <-release:
					}
					return model.Message{Role: "assistant", Content: "Child finished."}, nil
				}), "fixture"
			}
			a.Provider = turnFunc(func(_ context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				last := msgs[len(msgs)-1]
				if last.Role == "user" && last.Content == "Main request." && scenario != "independent turn" {
					return model.Message{Role: "assistant", Calls: []model.Call{toolCall("stop", "subagent", map[string]string{"action": "stop", "agent": "reviewer"})}}, nil
				}
				if scenario != "independent turn" && (last.Role != "tool" || !strings.Contains(last.Content, "Stopped reviewer")) {
					return model.Message{}, errors.New("missing stop receipt: " + last.Content)
				}
				close(answered)
				return model.Message{Role: "assistant", Content: "Main answered."}, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			done := make(chan struct{})
			finished := make(chan error, 1)
			var runErr error
			go func() {
				defer close(done)
				runErr = a.RunInteractiveChild(ctx, ctx, row, model.Message{Content: "Direct child request."}, a.Confirm, func(err error) { finished <- err })
			}()
			defer func() { cancel(); <-done }()
			select {
			case <-waiting:
			case <-done:
				t.Fatal("child did not start", runErr)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			role, err := a.Session.QueueForegroundInput("Main request.", nil, "")
			if err != nil || role != "user" {
				t.Fatal(role, err)
			}
			select {
			case <-answered:
			case <-done:
				if runErr != nil {
					t.Fatal(runErr)
				}
				select {
				case <-answered:
				default:
					t.Fatal("main did not answer")
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if scenario == "independent turn" {
				select {
				case <-finished:
					t.Fatal("main ended the child turn")
				default:
				}
				close(release)
			}
			<-done
			if runErr != nil {
				t.Fatal(runErr)
			}
			childErr := <-finished
			if (scenario != "independent turn") != errors.Is(childErr, context.Canceled) {
				t.Fatal(childErr)
			}
			if a.Session.HasPendingForegroundWork() {
				t.Fatal("settled work remained queued")
			}
		})
	}
}

func TestChildAnswersWhileAnotherRequestIsOpen(t *testing.T) {
	for _, source := range []string{"sibling", "main", "parent", "delegated parent"} {
		t.Run(source, func(t *testing.T) {
			testConcurrentChildPrompt(t, source)
		})
	}
}

func testConcurrentChildPrompt(t *testing.T, source string) {
	a, _ := newTestAgent(t, "ask")
	nested := source == "parent" || source == "delegated parent"
	for _, name := range []string{"first", "second"} {
		child, err := a.Session.OpenChild(name)
		if err != nil {
			t.Fatal(err)
		}
		if nested && name == "first" {
			helper, err := child.OpenChild("second")
			if err != nil {
				t.Fatal(err)
			}
			if err := helper.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if err := child.Close(); err != nil {
			t.Fatal(err)
		}
	}
	rows := a.Session.AgentRoster()
	if rows[0].Name != "first" {
		rows[0], rows[1] = rows[1], rows[0]
	}
	first, second := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	provider := turnFunc(func(ctx context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		switch msgs[len(msgs)-1].Content {
		case "Hold.":
			close(first)
			select {
			case <-ctx.Done():
				return model.Message{}, ctx.Err()
			case <-release:
			}
		case "Answer now.":
			close(second)
		default:
			return model.Message{}, errors.New("unexpected prompt")
		}
		return model.Message{Role: "assistant", Content: "Done."}, nil
	})
	a.Provider = provider
	a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) { return provider, "fixture" }
	rootPreparing := make(chan struct{})
	finishPreparation := make(chan struct{})
	releaseRoot := sync.OnceFunc(func() { close(finishPreparation) })
	if source == "delegated parent" {
		// Hold the root between scheduling the parent and admitting its next model
		// request. The delegated parent already owns a separate foreground host.
		calls := 0
		a.RequestStarted = func() {
			calls++
			if calls == 2 {
				close(rootPreparing)
				<-finishPreparation
			}
		}
	}
	if source == "delegated parent" {
		a.Provider = turnFunc(func(_ context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
			if msgs[len(msgs)-1].Content == "Delegate." {
				call := toolCall("lead", "subagent", map[string]string{"action": "message", "agent": "first", "message": "Hold."})
				return model.Message{Role: "assistant", Calls: []model.Call{call}}, nil
			}
			return model.Message{Role: "assistant", Content: "Done."}, nil
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		if source == "delegated parent" {
			runErr = a.Run(ctx, "Delegate.")
		} else if source == "main" {
			runErr = a.Run(ctx, "Hold.")
		} else {
			runErr = a.RunInteractiveChild(ctx, ctx, rows[0], model.Message{Content: "Hold."}, a.Confirm, func(error) {})
		}
	}()
	defer func() { releaseRoot(); cancel(); <-done }()
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if source == "delegated parent" {
		select {
		case <-rootPreparing:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	target := rows[1]
	if nested {
		target = rows[0].Agents[0]
	}
	if err := a.SubmitChildPrompt(ctx, target, model.Message{Content: "Answer now."}, a.Confirm); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(release)
	if source == "delegated parent" {
		releaseRoot()
	}
	<-done
	if runErr != nil {
		t.Fatal(runErr)
	}
	if nested {
		lead, err := a.Session.OpenChild("first")
		if err != nil {
			t.Fatal(err)
		}
		defer lead.Close()
		work, err := lead.SavedChildWork("second")
		if err != nil || work.Outcome != "completed" {
			t.Fatal(work, err)
		}
		other, err := a.Session.SavedChildWork("second")
		if err != nil || other.Outcome != "" {
			t.Fatal("same-named sibling received the task", other, err)
		}
	}
	if a.Session.HasPendingForegroundWork() {
		t.Fatal("unsettled work")
	}
}

func TestCloseListedChildChecksSelectedConversation(t *testing.T) {
	a, store := newTestAgent(t, "ask")
	lead, err := a.Session.OpenChild("lead")
	if err != nil {
		t.Fatal(err)
	}
	helper, err := lead.OpenChild("helper")
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lead.Close(); err != nil {
		t.Fatal(err)
	}
	row := a.Session.AgentRoster()[0].Agents[0]
	if err := a.CloseListedChild(row, false); err != nil {
		t.Fatal(err)
	}
	detail, err := session.Inspect(store, a.Workspace.Root, row.Address, 0)
	if err != nil || detail.ID != row.ID {
		t.Fatal("closed transcript", detail.ID, err)
	}
	lead, err = a.Session.OpenChild("lead")
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := lead.OpenChild("helper")
	if err != nil {
		t.Fatal(err)
	}
	id := replacement.ID()
	if err := replacement.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lead.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.CloseListedChild(row, false); err == nil {
		t.Fatal("accepted a stale row")
	}
	if got := a.Session.AgentRoster()[0].Agents[0].ID; got != id {
		t.Fatalf("replacement = %s, want %s", got, id)
	}
}

func TestHiddenActivityPrioritizesUserInput(t *testing.T) {
	main := &Agent{Session: session.NewEphemeral(t.TempDir())}
	main.rosterTurn.Store(&rosterTurn{state: "has a question"})
	reviewer := &Agent{agentName: "reviewer"}
	reviewer.rosterTurn.Store(&rosterTurn{state: "needs approval"})
	worker := &Agent{agentName: "worker"}
	worker.rosterTurn.Store(&rosterTurn{})
	main.runningChildren.Store("reviewer", reviewer)
	main.runningChildren.Store("worker", worker)
	for selected, want := range map[string]string{
		"":         "reviewer needs approval",
		"reviewer": "main has a question",
		"worker":   "2 agents require attention",
	} {
		if note := main.HiddenActivity(selected); !note.NeedsAttention || note.Text != want {
			t.Errorf("selected %q: %+v, want %q", selected, note, want)
		}
	}
}

// A change on main applies before the child's next tool call, including a
// turn typed on its own screen while its model request is already in flight.
func TestChildToolUsesCurrentPermissionMode(t *testing.T) {
	for _, tc := range []struct {
		name, initial, next, own string
		ask                      bool
	}{
		{"parent tightens", "full-access", "ask", "", true},
		{"parent loosens", "ask", "full-access", "", false},
		{"profile requires review", "auto", "full-access", "ask", true},
		{"personal profile permits edit", "ask", "ask", "full-access", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, store := newTestAgent(t, tc.initial)
			a.Profile = store
			profileName := ""
			if tc.own != "" {
				profileName = "reviewer"
				dir := filepath.Join(store, "agents", profileName)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(`{"description":"Review","permission_mode":"`+tc.own+`"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
				return turnFunc(func(_ context.Context, msgs []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
					if msgs[len(msgs)-1].Role == "user" {
						if err := a.SetPermissionMode(tc.next); err != nil {
							return model.Message{}, err
						}
						return model.Message{Role: "assistant", Calls: []model.Call{toolCall("edit", "write_file", map[string]string{"path": "reviewed.txt", "content": "reviewed"})}}, nil
					}
					return model.Message{Role: "assistant", Content: "Finished."}, nil
				}), "fixture"
			}
			child, err := a.openProfiledChild("worker", profileName)
			if err != nil {
				t.Fatal(err)
			}
			if err := child.close(false); err != nil {
				t.Fatal(err)
			}
			asked := 0
			err = a.RunChildPrompt(context.Background(), a.Session.AgentRoster()[0], "Write the review.", func(context.Context, ApprovalPrompt) (string, error) { asked++; return "no", nil })
			if err != nil {
				t.Fatal(err)
			}
			if (asked == 1) != tc.ask || asked > 1 {
				t.Fatalf("prompt count %d", asked)
			}
			data, err := os.ReadFile(filepath.Join(a.Workspace.Root, "reviewed.txt"))
			if tc.ask && !os.IsNotExist(err) || !tc.ask && (err != nil || string(data) != "reviewed") {
				t.Fatalf("file %q, %v", data, err)
			}
		})
	}
}

func TestUpdateHoldWakesUntilAllChildApprovalsAreAnswered(t *testing.T) {
	child, _ := newTestAgent(t, "ask")
	host := &askChildren{approvals: make(chan *childApproval)}
	wake := host.watchApproval()
	ask := func() (*childApproval, <-chan struct{}) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			host.requestApproval(context.Background(), "checker", child, nil, "review")
		}()
		return <-host.approvals, done
	}
	first, firstDone := ask()
	second, secondDone := ask()
	select {
	case <-wake:
	default:
		t.Fatal("child approval did not wake the held turn")
	}
	first.answer <- approvalAnswer{allow: true}
	<-firstDone
	select {
	case <-host.watchApproval():
	default:
		t.Fatal("parent can still be needed for the second approval")
	}
	second.answer <- approvalAnswer{allow: true}
	<-secondDone
	select {
	case <-host.watchApproval():
		t.Fatal("completed approvals should allow another hold")
	default:
	}
}
