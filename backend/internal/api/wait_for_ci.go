package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/gitprovider"
	"aduana/backend/internal/store"
)

const (
	// ciCheckEvery is how often a waiting commit's statuses are read. A signed webhook
	// reads them at once.
	ciCheckEvery = 15 * time.Second
	// ciTimeout is how long a commit may wait for CI before it is skipped.
	ciTimeout = 2 * time.Hour
	// ciNoChecksTimeout is how long a commit waits for its first check. A repo whose CI
	// reports nothing by then most likely has no CI, so the commit is built.
	ciNoChecksTimeout = 60 * time.Second
)

// checkWaitingBuilds reads the commit statuses of builds waiting for CI. A commit whose
// checks all pass, or that gets no check at all within ciNoChecksTimeout, is queued; one
// with a failed check, or still unfinished after ciTimeout, is skipped. While they're
// pending, the checks are kept so people can see them.
func (s *Server) checkWaitingBuilds(ctx context.Context) {
	due, err := s.q.WaitingBuildsDue(ctx, int32(ciCheckEvery/time.Second))
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "builds: listing builds waiting for CI", "error", err)
		}
		return
	}
	type result struct {
		checks []gitprovider.Check
		err    error
	}
	read := map[string]result{} // Apps on the same repo and commit share one request.
	for _, b := range due {
		key := b.GitConnectionID.String() + "|" + b.Repo + "|" + b.CommitSha
		res, ok := read[key]
		if !ok {
			provider, err := s.gitProvider(b.Provider, b.BaseUrl, b.ConnectionName, b.TokenCipher, b.TokenDek, b.GithubAppID, b.SkipTlsVerify)
			if err != nil {
				slog.ErrorContext(ctx, "builds: opening token", "error", err)
				continue
			}
			res.checks, res.err = provider.CommitChecks(ctx, b.Repo, b.CommitSha)
			read[key] = res
		}
		if err := s.settleWaitingBuild(ctx, b, res.checks, res.err); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "builds: checking CI", "build", b.ID, "error", err)
		}
	}
}

func (s *Server) settleWaitingBuild(ctx context.Context, b store.WaitingBuildsDueRow, checks []gitprovider.Check, readErr error) error {
	if checks == nil {
		checks = []gitprovider.Check{}
	}
	raw, err := json.Marshal(checks)
	if err != nil {
		return err
	}
	state := gitprovider.Summarize(checks)
	age := time.Since(b.CreatedAt)
	timedOut := age > ciTimeout
	// No CI: nothing reported on the commit within ciNoChecksTimeout.
	noCI := readErr == nil && state == gitprovider.CINone && age > ciNoChecksTimeout
	// A Git server that can't be reached keeps the commit waiting, until the timeout.
	if readErr != nil && !timedOut {
		return s.q.RecordCIChecks(ctx, store.RecordCIChecksParams{ID: b.ID, CiChecks: raw, Message: "Couldn't read CI status: " + gitTrouble(readErr) + "."})
	}
	if readErr == nil && !timedOut && !noCI && (state == gitprovider.CIPending || state == gitprovider.CINone) {
		return s.q.RecordCIChecks(ctx, store.RecordCIChecksParams{ID: b.ID, CiChecks: raw, Message: ciProgress(checks)})
	}
	ev := audit.Event{TargetType: "build", TargetID: b.ID.String(),
		Changes: map[string]any{"app": b.AppID, "commit": b.CommitSha, "checks": checks}}
	var message string
	switch {
	case readErr == nil && state == gitprovider.CISuccess:
		ev.Action = "build.ci.passed"
	case noCI:
		ev.Action = "build.ci.none"
	case readErr == nil && state == gitprovider.CIFailure:
		ev.Action = "build.ci.failed"
		message = "CI failed: " + strings.Join(checkNames(checks, gitprovider.CheckFailure), ", ")
	default:
		ev.Action = "build.ci.timeout"
		message = fmt.Sprintf("CI didn't report a result within %s.", humanHours(ciTimeout))
		if readErr != nil {
			message = fmt.Sprintf("Couldn't read CI status within %s: %s", humanHours(ciTimeout), gitTrouble(readErr)+".")
		}
	}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		var err error
		if message == "" {
			_, err = q.ReleaseWaitingBuild(ctx, store.ReleaseWaitingBuildParams{ID: b.ID, CiChecks: raw})
		} else {
			_, err = q.SkipWaitingBuild(ctx, store.SkipWaitingBuildParams{ID: b.ID, CiChecks: raw, Message: message})
		}
		// No row: Build now, turning the switch off, or a newer commit got there first.
		if errors.Is(err, pgx.ErrNoRows) {
			return audit.ErrNoChange
		}
		return err
	})
	if errors.Is(err, audit.ErrNoChange) {
		return nil
	}
	return err
}

// ciProgress says how far a commit's checks have got, such as "2 of 3 checks done".
func ciProgress(checks []gitprovider.Check) string {
	if len(checks) == 0 {
		return "Waiting for CI to report on this commit."
	}
	done := len(checks) - len(checkNames(checks, gitprovider.CheckPending))
	noun := "checks"
	if len(checks) == 1 {
		noun = "check"
	}
	return fmt.Sprintf("Waiting for CI: %d of %d %s done.", done, len(checks), noun)
}

func checkNames(checks []gitprovider.Check, state string) []string {
	var out []string
	for _, c := range checks {
		if c.State == state {
			out = append(out, c.Name)
		}
	}
	return out
}

func humanHours(d time.Duration) string {
	if h := int(d.Hours()); h == 1 {
		return "1 hour"
	} else if h > 1 {
		return fmt.Sprintf("%d hours", h)
	}
	return fmt.Sprintf("%d minutes", int(d.Minutes()))
}
