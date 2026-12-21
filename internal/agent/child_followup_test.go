package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

func TestResumeJoinedChildFeedback(t *testing.T) {
	for _, promoted := range []bool{false, true} {
		t.Run(fmt.Sprintf("promoted=%t", promoted), func(t *testing.T) {
			a, store := newTestAgent(t, "full-access")
			c, err := a.Session.OpenChild("writer")
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			check(err)
			work := session.ChildTask{Agent: "writer", ChildID: c.ID(), WorkID: "first"}
			later := work
			later.WorkID, later.WaitingMessage = "later", "Queued"
			for _, task := range []session.ChildTask{work, later} {
				call := model.Call{ID: task.WorkID, Name: "subagent"}
				check(a.Session.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
				check(a.Session.Start(call, "Delegate"))
				check(a.Session.FinishTool(call.ID, "completed", session.ToolResultRecord{Text: "OK", ChildTask: &task}))
			}
			check(c.BeginTurn(model.Message{Role: "user", Content: "First", ChildWorkID: "first"}, "system", false))
			for _, text := range []string{"One", "Two"} {
				delivery, err := c.PostParentFeedback("first", text, text, "")
				check(err)
				if delivery != "queued" {
					t.Fatal(delivery)
				}
			}
			check(c.AppendReply(model.Message{Role: "assistant", Content: "First finished."}))
			if promoted {
				waiting := c.FeedbackAfter(work)
				later.Followup, later.WaitingMessage = later.WaitingMessage, ""
				waiting = append(waiting, later)
				joinWaitingMessages(waiting)
				_, err := a.Session.FinishChildBatch(work, work.Report("completed", "First finished."), waiting)
				check(err)
			}
			check(c.Close())
			id := a.Session.ID()
			check(a.Session.Close())
			a.Session, err = session.OpenID(store, a.Workspace.Root, id)
			check(err)
			requests, reports := 0, 0
			a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) {
				return turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
					requests++
					if got := h[len(h)-1].Content; got != "One\n\nTwo\n\nQueued" {
						return model.Message{}, fmt.Errorf("joined prompt %q", got)
					}
					return model.Message{Role: "assistant", Content: "Joined finished."}, nil
				}), "fixture"
			}
			a.Provider = turnFunc(func(_ context.Context, h []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
				last := h[len(h)-1].Content
				if strings.Contains(last, `"work_id":"first"`) || strings.Contains(last, `"work_id":"One"`) {
					reports++
				}
				return model.Message{Role: "assistant", Content: "Received."}, nil
			})
			check(a.ResumeRequest(context.Background()))
			if requests != 1 || reports != 2 || a.Session.HasPendingForegroundWork() {
				t.Fatalf("child requests %d, parent reports %d", requests, reports)
			}
			c, err = a.Session.OpenChild("writer")
			check(err)
			defer c.Close()
			if c.UnreadParentFeedback() != 0 {
				t.Fatal("feedback survived delivery")
			}
		})
	}
}
