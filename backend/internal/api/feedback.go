package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// --- Feedback about aduana ---
//
// Everyone signed in reads all of it, sends ideas and problems, and adds a +1, in the web
// app or through their MCP client. People with feedback:manage move it along or delete it.

const (
	maxFeedbackTitle   = 120
	maxFeedbackDetails = 4000
	maxFeedbackReason  = 500
	// maxFeedbackPerStatus is how many of each status a list returns; the counts are whole.
	maxFeedbackPerStatus = 100
)

var (
	feedbackKinds    = []string{"idea", "problem"}
	feedbackStatuses = []string{"open", "planned", "done", "declined"}
)

// feedbackID reads the number in the URL.
func feedbackID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, "feedbackID"), 10, 64)
	if err != nil || id < 1 {
		return 0, errNotFound
	}
	return id, nil
}

func (s *Server) listFeedback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status, search := r.URL.Query().Get("status"), strings.TrimSpace(r.URL.Query().Get("search"))
	if status != "" && !slices.Contains(feedbackStatuses, status) {
		s.fail(w, r, badRequest("status must be open, planned, done or declined"))
		return
	}
	if utf8.RuneCountInString(search) > 200 || strings.ContainsRune(search, 0) {
		s.fail(w, r, badRequest("search for at most 200 characters"))
		return
	}
	rows, err := s.q.ListFeedback(ctx, store.ListFeedbackParams{Search: search, Status: status,
		UserID: sessionFrom(ctx).UserID, MaxRows: maxFeedbackPerStatus})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	counted, err := s.q.CountFeedback(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	counts := map[string]int64{}
	for _, st := range feedbackStatuses {
		counts[st] = 0
	}
	for _, c := range counted {
		counts[c.Status] = c.Count
	}
	writeJSON(w, http.StatusOK, map[string]any{"feedback": rows, "counts": counts})
}

func (s *Server) getFeedback(w http.ResponseWriter, r *http.Request) {
	id, err := feedbackID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeFeedback(w, r, http.StatusOK, id)
}

// writeFeedback answers with one item as the caller sees it.
func (s *Server) writeFeedback(w http.ResponseWriter, r *http.Request, status int, id int64) {
	row, err := s.q.GetFeedback(r.Context(), store.GetFeedbackParams{ID: id, UserID: sessionFrom(r.Context()).UserID})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, status, row)
}

type feedbackRequest struct {
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Details string `json:"details"`
}

func (req *feedbackRequest) check() error {
	req.Title, req.Details = strings.Join(strings.Fields(req.Title), " "), strings.TrimSpace(req.Details)
	switch {
	case !slices.Contains(feedbackKinds, req.Kind):
		return badRequest("choose whether this is an idea or a problem")
	case req.Title == "" || utf8.RuneCountInString(req.Title) > maxFeedbackTitle:
		return badRequest("enter a title of at most 120 characters")
	case utf8.RuneCountInString(req.Details) > maxFeedbackDetails:
		return badRequest("the details can be at most 4,000 characters")
	case strings.ContainsRune(req.Title+req.Details, 0):
		return badRequest("the text has characters that can't be saved")
	}
	return nil
}

func (s *Server) createFeedback(w http.ResponseWriter, r *http.Request) {
	var req feedbackRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.check(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	// Everyone can read it, and problems are often pasted from logs.
	title, details := s.maskLog(ctx, req.Title), s.maskLog(ctx, req.Details)
	via := ""
	if p := principalFrom(ctx); p != nil {
		via = p.client
	}
	by := sessionFrom(ctx).UserID
	var id int64
	ev := audit.Event{Action: "feedback.create", TargetType: "feedback", Changes: map[string]any{"kind": req.Kind, "title": title}}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		row, err := q.CreateFeedback(ctx, store.CreateFeedbackParams{Kind: req.Kind, Title: title, Details: details, Via: via, CreatedBy: &by})
		if err != nil {
			return err
		}
		id, ev.TargetID = row.ID, strconv.FormatInt(row.ID, 10)
		_, err = q.AddFeedbackVote(ctx, store.AddFeedbackVoteParams{FeedbackID: id, UserID: by})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeFeedback(w, r, http.StatusCreated, id)
}

// voteFeedback adds the caller's +1 (PUT) or takes it back (DELETE). Doing either twice
// changes nothing.
func (s *Server) voteFeedback(w http.ResponseWriter, r *http.Request) {
	id, err := feedbackID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "feedback.vote", TargetType: "feedback", TargetID: strconv.FormatInt(id, 10)}
	if r.Method == http.MethodDelete {
		ev.Action = "feedback.unvote"
	}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		f, err := q.LockFeedback(ctx, id)
		if err != nil {
			return err
		}
		switch f.Status {
		case "done":
			return conflict("this is already done. If something is still missing, send new feedback")
		case "declined":
			return conflict("this was declined, so it no longer takes votes")
		}
		ev.Changes = map[string]any{"title": f.Title}
		var n int64
		if r.Method == http.MethodDelete {
			n, err = q.RemoveFeedbackVote(ctx, store.RemoveFeedbackVoteParams{FeedbackID: id, UserID: by})
		} else {
			n, err = q.AddFeedbackVote(ctx, store.AddFeedbackVoteParams{FeedbackID: id, UserID: by})
		}
		if err == nil && n == 0 {
			return audit.ErrNoChange
		}
		return err
	})
	if err != nil && !errors.Is(err, audit.ErrNoChange) {
		s.fail(w, r, err)
		return
	}
	s.writeFeedback(w, r, http.StatusOK, id)
}

// setFeedbackStatus moves an item along. Declining takes a reason, which everyone sees.
func (s *Server) setFeedbackStatus(w http.ResponseWriter, r *http.Request) {
	id, err := feedbackID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case !slices.Contains(feedbackStatuses, req.Status):
		err = badRequest("status must be open, planned, done or declined")
	case req.Status == "declined" && (req.Reason == "" || utf8.RuneCountInString(req.Reason) > maxFeedbackReason):
		err = badRequest("give a reason of at most 500 characters")
	case req.Status != "declined" && req.Reason != "":
		err = badRequest("only declined feedback takes a reason")
	case strings.ContainsRune(req.Reason, 0):
		err = badRequest("the text has characters that can't be saved")
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "feedback.status", TargetType: "feedback", TargetID: strconv.FormatInt(id, 10)}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		before, err := q.LockFeedback(ctx, id)
		if err != nil {
			return err
		}
		if before.Status == req.Status && before.Reason == req.Reason {
			return audit.ErrNoChange
		}
		changes := map[string]any{"title": before.Title, "from": before.Status, "to": req.Status}
		if req.Reason != "" {
			changes["reason"] = req.Reason
		}
		ev.Changes = changes
		return q.SetFeedbackStatus(ctx, store.SetFeedbackStatusParams{ID: id, Status: req.Status, Reason: req.Reason})
	})
	if err != nil && !errors.Is(err, audit.ErrNoChange) {
		s.fail(w, r, err)
		return
	}
	s.writeFeedback(w, r, http.StatusOK, id)
}

// deleteFeedback removes an item and its votes for good, such as one that holds something
// private. The record doesn't repeat its text.
func (s *Server) deleteFeedback(w http.ResponseWriter, r *http.Request) {
	id, err := feedbackID(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "feedback.delete", TargetType: "feedback", TargetID: strconv.FormatInt(id, 10)}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		gone, err := q.DeleteFeedback(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"kind": gone.Kind, "status": gone.Status, "author": gone.CreatedBy}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
