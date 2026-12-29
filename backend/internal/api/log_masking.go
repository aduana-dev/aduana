package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/logmask"
	"aduana/backend/internal/store"
	"aduana/backend/internal/telemetry"
)

// --- Masking secrets in apps' logs ---
//
// Lines are masked twice: by each cluster's collector before they are stored or sent on,
// and here before they are shown, which covers live logs, build logs and lines stored
// before a rule existed. Masking a masked line again changes nothing.

// maskerReload is how long a replica keeps the rules it read. Another replica's change
// reaches it within this.
const maskerReload = 15 * time.Second

type maskerCache struct {
	mu sync.Mutex
	m  *logmask.Masker
	at time.Time
}

// logMasker is the masking for the current rules.
func (s *Server) logMasker(ctx context.Context) *logmask.Masker {
	c := &s.masks
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m != nil && time.Since(c.at) < maskerReload {
		return c.m
	}
	rules, err := logMaskRules(ctx, s.q)
	if err != nil {
		// The built-in rules, or the last ones read, still apply.
		slog.ErrorContext(ctx, "log masking: reading the rules", "error", err)
		if c.m == nil {
			c.m = logmask.New(nil)
		}
		c.at = time.Now()
		return c.m
	}
	c.m, c.at = logmask.New(rules), time.Now()
	return c.m
}

// forgetLogMasker makes the next line read the rules again, after a change.
func (s *Server) forgetLogMasker() {
	s.masks.mu.Lock()
	s.masks.m = nil
	s.masks.mu.Unlock()
}

// maskLog masks the secrets in text.
func (s *Server) maskLog(ctx context.Context, text string) string {
	if text == "" {
		return text
	}
	return s.logMasker(ctx).Mask(text)
}

// maskLogLines masks stored log lines in place.
func (s *Server) maskLogLines(ctx context.Context, lines []telemetry.LogLine) {
	m := s.logMasker(ctx)
	for i := range lines {
		lines[i].Body = m.Mask(lines[i].Body)
	}
}

func logMaskRules(ctx context.Context, q *store.Queries) ([]logmask.Rule, error) {
	rows, err := q.ListLogMaskRules(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]logmask.Rule, len(rows))
	for i, r := range rows {
		out[i] = logmask.Rule{Name: r.Name, Pattern: r.Pattern}
	}
	return out, nil
}

type logMaskRuleRequest struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

func (req *logMaskRuleRequest) check() error {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || utf8.RuneCountInString(req.Name) > logmask.MaxNameLength {
		return badRequest("enter a name of at most 80 characters")
	}
	if err := logmask.Validate(req.Pattern); err != nil {
		return badRequest(err.Error())
	}
	return nil
}

func (s *Server) listLogMasking(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListLogMaskRules(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// Each built-in rule's example, as it shows once masked.
	m := logmask.New(nil)
	type builtin struct {
		logmask.Builtin
		Masked string `json:"masked"`
	}
	builtins := make([]builtin, len(logmask.Builtins))
	for i, b := range logmask.Builtins {
		builtins[i] = builtin{b, m.Mask(b.Example)}
	}
	writeJSON(w, http.StatusOK, map[string]any{"builtins": builtins, "rules": rows, "maxRules": logmask.MaxRules})
}

// previewLogMasking masks a sample with the built-in rules, the saved ones and, when given,
// a pattern not saved yet, so an operator can try a rule before adding it.
func (s *Server) previewLogMasking(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pattern string `json:"pattern"`
		Sample  string `json:"sample"`
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if len(req.Sample) > 10000 {
		s.fail(w, r, badRequest("the sample can be at most 10,000 characters"))
		return
	}
	rules, err := logMaskRules(r.Context(), s.q)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if strings.TrimSpace(req.Pattern) != "" {
		if err := logmask.Validate(req.Pattern); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		rules = append(rules, logmask.Rule{Name: "draft", Pattern: req.Pattern})
	}
	writeJSON(w, http.StatusOK, map[string]any{"masked": logmask.New(rules).Mask(req.Sample)})
}

func (s *Server) createLogMaskRule(w http.ResponseWriter, r *http.Request) {
	var req logMaskRuleRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.check(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var out store.LogMaskRule
	ev := audit.Event{Action: "log_mask_rule.create", TargetType: "log_mask_rule", TargetID: req.Name,
		Changes: map[string]any{"name": req.Name, "pattern": req.Pattern}}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		n, err := q.CountLogMaskRules(ctx)
		if err != nil {
			return err
		}
		if n >= logmask.MaxRules {
			return conflict("there are already 50 masking rules. Remove one before adding another")
		}
		out, err = q.CreateLogMaskRule(ctx, store.CreateLogMaskRuleParams{Name: req.Name, Pattern: req.Pattern, CreatedBy: &by})
		if err != nil {
			return err
		}
		ev.TargetID = out.ID.String()
		return s.rebuildMaskingBundles(ctx, q, ev)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.forgetLogMasker()
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) updateLogMaskRule(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "ruleID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req logMaskRuleRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.check(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var out store.LogMaskRule
	changes := map[string]any{"name": req.Name, "pattern": req.Pattern}
	ev := audit.Event{Action: "log_mask_rule.update", TargetType: "log_mask_rule", TargetID: id.String(), Changes: changes}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		before, err := q.GetLogMaskRule(ctx, id)
		if err != nil {
			return err
		}
		if before.Name == req.Name && before.Pattern == req.Pattern {
			out = before
			return audit.ErrNoChange
		}
		changes["previousPattern"] = before.Pattern
		if out, err = q.UpdateLogMaskRule(ctx, store.UpdateLogMaskRuleParams{ID: id, Name: req.Name, Pattern: req.Pattern}); err != nil {
			return err
		}
		if before.Pattern == req.Pattern {
			return nil // A new name changes no collector.
		}
		return s.rebuildMaskingBundles(ctx, q, ev)
	})
	if err != nil && !errors.Is(err, audit.ErrNoChange) {
		s.fail(w, r, err)
		return
	}
	s.forgetLogMasker()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteLogMaskRule(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "ruleID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "log_mask_rule.delete", TargetType: "log_mask_rule", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		gone, err := q.DeleteLogMaskRule(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": gone.Name, "pattern": gone.Pattern}
		return s.rebuildMaskingBundles(ctx, q, ev)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.forgetLogMasker()
	w.WriteHeader(http.StatusNoContent)
}

// rebuildMaskingBundles sends every cluster that stores logs a cluster bundle with the
// current rules, so its collector masks new lines with them.
func (s *Server) rebuildMaskingBundles(ctx context.Context, q *store.Queries, ev *audit.Event) error {
	clusters, err := q.ListClusters(ctx)
	if err != nil {
		return err
	}
	rebuilt := []uuid.UUID{}
	for _, c := range clusters {
		if t := s.telemetryTarget(c); t == nil || !t.Settings.Logs.On {
			continue
		}
		if err := s.buildClusterBundle(ctx, q, c); err != nil {
			return err
		}
		rebuilt = append(rebuilt, c.ID)
	}
	changes, _ := ev.Changes.(map[string]any)
	if changes == nil {
		changes = map[string]any{}
	}
	changes["clusters"] = rebuilt
	ev.Changes = changes
	return nil
}
