package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"aduana/backend/internal/mcpsrv"
	"aduana/backend/internal/store"
)

type feedbackList struct {
	Feedback []store.ListFeedbackRow `json:"feedback"`
	Counts   map[string]int          `json:"counts"`
}

func (c *client) feedback(query string) feedbackList {
	c.e.t.Helper()
	var out feedbackList
	c.must(200, "GET", "/feedback"+query, nil).json(c.e.t, &out)
	return out
}

func (c *client) sendFeedback(kind, title, details string) store.GetFeedbackRow {
	c.e.t.Helper()
	var out store.GetFeedbackRow
	c.must(201, "POST", "/feedback", feedbackRequest{Kind: kind, Title: title, Details: details}).json(c.e.t, &out)
	return out
}

func TestFeedback(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	ada, adaID := e.addUser("ada@test.local", "Developer")
	bob, _ := e.addUser("bob@test.local", "Developer")

	for _, bad := range []feedbackRequest{
		{Kind: "rant", Title: "x"}, {Kind: "idea", Title: "  "}, {Kind: "idea", Title: strings.Repeat("é", 121)},
		{Kind: "idea", Title: "x", Details: strings.Repeat("x", 4001)}, {Kind: "idea", Title: "a\x00b"},
	} {
		ada.must(400, "POST", "/feedback", bad)
	}

	// Whoever sends it has voted for it, and what they paste is masked like logs are.
	cron := ada.sendFeedback("idea", "Scheduled jobs", "Run a container every night")
	leak := ada.sendFeedback("problem", "Build fails", "error: password=hunter2hunter2")
	if cron.Votes != 1 || !cron.Voted || cron.Status != "open" || cron.Author == "" || cron.Via != "" {
		t.Fatalf("created: %+v", cron)
	}
	if strings.Contains(leak.Details, "hunter2hunter2") || !strings.Contains(leak.Details, "***") {
		t.Fatalf("a pasted secret was saved: %q", leak.Details)
	}

	// Everyone sees it. A second +1 counts once, and it can be taken back.
	path := fmt.Sprintf("/feedback/%d", cron.ID)
	if got := bob.feedback(""); len(got.Feedback) != 2 || got.Feedback[0].Voted || got.Counts["open"] != 2 || got.Counts["done"] != 0 {
		t.Fatalf("list: %+v", got)
	}
	var item store.GetFeedbackRow
	bob.must(200, "PUT", path+"/vote", map[string]any{})
	bob.must(200, "PUT", path+"/vote", map[string]any{}).json(t, &item)
	if item.Votes != 2 || !item.Voted {
		t.Fatalf("voted twice: %+v", item)
	}
	if got := ada.feedback(""); got.Feedback[0].ID != cron.ID || got.Feedback[0].Votes != 2 {
		t.Fatalf("most votes first: %+v", got.Feedback)
	}
	bob.must(200, "DELETE", path+"/vote", nil).json(t, &item)
	if item.Votes != 1 || item.Voted {
		t.Fatalf("took the vote back: %+v", item)
	}

	// A search finds other wordings, and text that isn't a whole word.
	for search, want := range map[string]int{"schedule+a+job": 1, "nightly": 1, "queue": 0, "contain": 1, "%27%26%7C%21%28": 0, "build+container": 2} {
		if got := bob.feedback("?search=" + search); len(got.Feedback) != want {
			t.Errorf("search %q: want %d, got %+v", search, want, got.Feedback)
		}
	}
	bob.must(400, "GET", "/feedback?status=later", nil)

	// Only people with feedback:manage move it along. Declining needs a reason.
	status := func(s, reason string) map[string]string { return map[string]string{"status": s, "reason": reason} }
	bob.must(403, "PUT", path+"/status", status("planned", ""))
	admin.must(400, "PUT", path+"/status", status("later", ""))
	admin.must(400, "PUT", path+"/status", status("declined", " "))
	admin.must(400, "PUT", path+"/status", status("done", "why"))
	admin.must(200, "PUT", path+"/status", status("planned", ""))
	bob.must(200, "PUT", path+"/vote", map[string]any{})
	admin.must(200, "PUT", path+"/status", status("done", ""))
	bob.must(409, "DELETE", path+"/vote", nil)
	admin.must(200, "PUT", path+"/status", status("declined", "Use a queue")).json(t, &item)
	if item.Status != "declined" || item.Reason != "Use a queue" {
		t.Fatalf("declined: %+v", item)
	}
	ada.must(409, "PUT", path+"/vote", map[string]any{})
	if got := bob.feedback("?status=declined"); len(got.Feedback) != 1 || got.Feedback[0].Reason != "Use a queue" || got.Counts["open"] != 1 {
		t.Fatalf("declined list: %+v", got)
	}
	admin.must(200, "PUT", path+"/status", status("open", "")).json(t, &item)
	if item.Reason != "" || item.Votes != 2 {
		t.Fatalf("reopened: %+v", item)
	}

	ada.must(404, "GET", "/feedback/999", nil)
	ada.must(404, "PUT", "/feedback/999/vote", map[string]any{})
	ada.must(404, "GET", "/feedback/abc", nil)
	admin.must(404, "PUT", "/feedback/999/status", status("done", ""))

	// Deleting takes the votes along, and the record doesn't repeat what it said.
	private := bob.sendFeedback("problem", "Acme Corp can't sign in", "")
	gone := fmt.Sprintf("/feedback/%d", private.ID)
	ada.must(200, "PUT", gone+"/vote", map[string]any{})
	bob.must(403, "DELETE", gone, nil) // Not even its author
	admin.must(204, "DELETE", gone, nil)
	admin.must(404, "DELETE", gone, nil)
	ada.must(404, "GET", gone, nil)
	if got := ada.feedback(""); len(got.Feedback) != 2 {
		t.Fatalf("after deleting: %+v", got.Feedback)
	}

	events := admin.audit("&action=feedback")
	for _, action := range []string{"feedback.create", "feedback.vote", "feedback.unvote", "feedback.status", "feedback.delete"} {
		if !hasEvent(events, action, "success") {
			t.Errorf("%s not audited", action)
		}
	}
	votes := 0
	for _, ev := range events {
		if ev.Action == "feedback.delete" && strings.Contains(string(ev.Changes), "Acme") {
			t.Errorf("the deletion's record repeats the text: %s", ev.Changes)
		}
		if ev.Action == "feedback.vote" && ev.Outcome == "success" {
			votes++
		}
	}
	if votes != 3 {
		t.Errorf("a repeated +1 was recorded: %d votes in the audit log", votes)
	}

	// Feedback outlives its author's account; their +1 goes with it.
	if _, err := e.super.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, adaID); err != nil {
		t.Fatal(err)
	}
	if got := bob.feedback("?status=open"); len(got.Feedback) != 2 || got.Feedback[0].Author != "" || got.Feedback[0].Votes != 1 {
		t.Fatalf("after deleting the author: %+v", got.Feedback)
	}
}

// A connection that may only read still sends feedback, once the person has agreed to the
// text, and still changes nothing else.
func TestMCPFeedback(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	ada, _ := e.addUser("ada@test.local", "Developer")
	bob, _ := e.addUser("bob@test.local", "Developer")
	s := e.mcpSession(ada.mcpConnect("read").access)

	send := map[string]any{"kind": "idea", "title": "Scheduled jobs", "details": "Run a container every night"}
	with := func(args map[string]any, code string) map[string]any {
		out := map[string]any{"confirmation": code}
		for k, v := range args {
			out[k] = v
		}
		return out
	}
	callTool(t, s, "send_feedback", map[string]any{"kind": "rant", "title": "x"}, true, nil)
	var draft mcpsrv.FeedbackResultOut
	callTool(t, s, "send_feedback", send, false, &draft)
	if draft.Status != "needs_confirmation" || draft.Draft == nil || draft.Draft.Title != "Scheduled jobs" || draft.Confirmation == "" || len(draft.Similar) != 0 {
		t.Fatalf("draft: %+v", draft)
	}
	// A code is for one text only.
	other := map[string]any{"kind": "idea", "title": "Scheduled jobs", "details": "Something else"}
	var changed mcpsrv.FeedbackResultOut
	callTool(t, s, "send_feedback", with(other, draft.Confirmation), false, &changed)
	if changed.Status != "changed" || len(ada.feedback("").Feedback) != 0 {
		t.Fatalf("sent text nobody agreed to: %+v", changed)
	}
	var sent mcpsrv.FeedbackResultOut
	callTool(t, s, "send_feedback", with(send, draft.Confirmation), false, &sent)
	if sent.Status != "sent" || sent.Feedback.Votes != 1 || !strings.HasSuffix(sent.Feedback.From, "via Claude Code") ||
		sent.Feedback.URL != fmt.Sprintf("http://localhost/feedback?item=%d", sent.Feedback.Number) {
		t.Fatalf("sent: %+v", sent.Feedback)
	}

	// Someone else's agent finds it and adds their +1 instead.
	b := e.mcpSession(bob.mcpConnect("read").access)
	callTool(t, b, "send_feedback", map[string]any{"kind": "idea", "title": "Run jobs on a schedule"}, false, &draft)
	if len(draft.Similar) != 1 || draft.Similar[0].Number != sent.Feedback.Number {
		t.Fatalf("similar: %+v", draft.Similar)
	}
	number := map[string]any{"number": sent.Feedback.Number}
	var vote mcpsrv.FeedbackResultOut
	callTool(t, b, "vote_feedback", number, false, &vote)
	if vote.Status != "needs_confirmation" || vote.Feedback.Votes != 1 {
		t.Fatalf("vote preview: %+v", vote)
	}
	var voted mcpsrv.FeedbackResultOut
	callTool(t, b, "vote_feedback", with(number, vote.Confirmation), false, &voted)
	if voted.Status != "voted" || voted.Feedback.Votes != 2 || !voted.Feedback.YouVoted {
		t.Fatalf("voted: %+v", voted.Feedback)
	}
	callTool(t, b, "vote_feedback", number, false, &voted)
	if voted.Status != "already_voted" {
		t.Fatalf("voting again: %+v", voted)
	}
	var list mcpsrv.FeedbackListOut
	callTool(t, b, "list_feedback", nil, false, &list)
	if len(list.Feedback) != 1 || list.Feedback[0].Votes != 2 || list.Counts["open"] != 1 {
		t.Fatalf("list: %+v", list)
	}

	admin.must(200, "PUT", fmt.Sprintf("/feedback/%d/status", sent.Feedback.Number), map[string]string{"status": "declined", "reason": "Use a queue"})
	carol, _ := e.addUser("carol@test.local", "Developer")
	c := e.mcpSession(carol.mcpConnect("write").access)
	if msg := callTool(t, c, "vote_feedback", number, true, nil); !strings.Contains(msg, "Use a queue") {
		t.Fatalf("declined: %s", msg)
	}
	if msg := callTool(t, c, "vote_feedback", map[string]any{"number": 999}, true, nil); !strings.Contains(msg, "no feedback number 999") {
		t.Fatalf("unknown: %s", msg)
	}

	var ua string
	var changes json.RawMessage
	if err := e.app.QueryRow(context.Background(), `SELECT user_agent, changes FROM audit_events WHERE action = 'feedback.create'`).Scan(&ua, &changes); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ua, "mcp/Claude Code") {
		t.Fatalf("recorded as %q: %s", ua, changes)
	}
}
