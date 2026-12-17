package mcpsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"aduana/backend/internal/render"
)

// Blue/green: after a deploy the new version runs beside the live one, and serves only
// once promoted, by the app itself when it's set to or by someone.

const routePromote = "POST /projects/{projectID}/environments/{environmentID}/apps/{appID}/rollout/promote"

// apiRollout is the rollout part of the apps list.
type apiRollout struct {
	Phase             string     `json:"phase"`
	LiveRevision      int        `json:"liveRevision"`
	CandidateRevision *int       `json:"candidateRevision"`
	PreviousRevision  *int       `json:"previousRevision"`
	ScaleDownAt       *time.Time `json:"scaleDownAt"`
	Message           string     `json:"message"`
	Other             *struct {
		Ready   int    `json:"ready"`
		Desired int    `json:"desired"`
		Message string `json:"message"`
	} `json:"other"`
}

type RolloutOut struct {
	State           string     `json:"state" jsonschema:"waiting (the new version is healthy and waits to be promoted), starting (the new version isn't ready yet), failed (the new version isn't healthy), promoted (the new version serves and the previous one still runs until previousStopsAt), switching (moving onto or off blue/green), or idle"`
	LiveRevision    int        `json:"liveRevision" jsonschema:"the revision that gets the traffic"`
	NewRevision     *int       `json:"newRevision,omitempty" jsonschema:"the revision deployed but not serving yet"`
	NewInstances    string     `json:"newInstances,omitempty" jsonschema:"ready of desired instances of the new version"`
	Problem         string     `json:"problem,omitempty"`
	Preview         []string   `json:"preview,omitempty" jsonschema:"how to reach the new version before it is promoted"`
	PreviousStopsAt *time.Time `json:"previousStopsAt,omitempty"`
	Next            string     `json:"next,omitempty"`
}

// rollout says where a blue/green app's versions are, or nil for any other app.
func rollout(a apiApp) *RolloutOut {
	ro := a.Rollout
	if ro == nil {
		return nil
	}
	out := &RolloutOut{LiveRevision: ro.LiveRevision, Problem: ro.Message}
	switch ro.Phase {
	case "entering", "leaving":
		out.State = "switching"
	case "deploying":
		out.State, out.NewRevision = "starting", ro.CandidateRevision
	case "ready":
		out.State, out.NewRevision = "waiting", ro.CandidateRevision
		out.Next = "Promote it with promote once the person has checked it."
	case "failed":
		out.State, out.NewRevision = "failed", ro.CandidateRevision
		out.Next = "It can't be promoted. Fix it and deploy again, or abort it in the aduana web app."
	case "promoted":
		out.State, out.PreviousStopsAt = "promoted", ro.ScaleDownAt
	default:
		out.State = "idle"
	}
	if out.NewRevision != nil {
		if o := ro.Other; o != nil {
			out.NewInstances = fmt.Sprintf("%d/%d ready", o.Ready, o.Desired)
			if out.Problem == "" {
				out.Problem = o.Message
			}
		}
		out.Preview = previewText(a)
	}
	return out
}

// spec reads an app's latest settings.
func spec(a apiApp) (render.AppSpec, error) {
	var s render.AppSpec
	raw, err := json.Marshal(a.Spec)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(raw, &s)
}

// previewText is how people reach the version waiting to be promoted, per the app's settings.
func previewText(a apiApp) []string {
	s, err := spec(a)
	if err != nil {
		return nil
	}
	p := s.Deploy.BlueGreen.Preview
	url := func(r render.Route) string {
		if r.Path == "" || r.Path == "/" {
			return "https://" + r.Host
		}
		return "https://" + r.Host + r.Path
	}
	var out []string
	switch {
	case p.Mode == render.PreviewHeader && len(s.Routes) > 0:
		for _, r := range s.Routes {
			out = append(out, fmt.Sprintf("curl -H '%s: %s' %s", p.HeaderName, p.HeaderValue, url(r)))
		}
	case p.Mode == render.PreviewSubdomain && len(s.Routes) > 0:
		for _, r := range s.Routes {
			r.Host = render.PreviewHost(r.Host, p.Suffix)
			out = append(out, url(r))
		}
	default:
		out = append(out, "None: the app has no preview set, so the new version can't be reached before it is promoted. update_app_settings sets one for the next deploy.")
	}
	return out
}

type PromoteIn struct {
	Project      string `json:"project"`
	Environment  string `json:"environment"`
	App          string `json:"app"`
	Confirmation string `json:"confirmation,omitempty" jsonschema:"the code from the plan, after the person agreed to it. Leave empty to get the plan"`
}

type PromoteOut struct {
	Status       string   `json:"status" jsonschema:"needs_confirmation, plan_changed or promoted"`
	Instructions string   `json:"instructions,omitempty"`
	Confirmation string   `json:"confirmation,omitempty"`
	Plan         []string `json:"plan,omitempty"`
	Next         string   `json:"next,omitempty"`
}

const promoteIntro = "Nothing was promoted. Show this plan to the person, in full, and ask whether to go ahead. " +
	"Only if they agree, call this tool again with the same arguments and confirmation set to the code below."

// waitForPromotion names the apps among names that deploy blue/green and don't promote
// themselves, so their new version waits for promote.
func (c *call) waitForPromotion(ctx context.Context, ref envRef, names []string) []string {
	all, err := c.apps(ctx, ref)
	if err != nil {
		return nil // Only a hint: the deploy itself went through
	}
	var out []string
	for _, a := range all.Apps {
		if !slices.Contains(names, a.Name) {
			continue
		}
		if s, err := spec(a); err == nil && s.Deploy.IsBlueGreen() && !s.Deploy.BlueGreen.AutoPromote {
			out = append(out, a.Name)
		}
	}
	return out
}

func init() {
	destructive := true
	define(&mcp.Tool{Name: "promote", Title: "Promote a blue/green deploy",
		Description: "Moves all of a blue/green app's traffic to its new version. After a deploy the new version runs beside the live one and, unless the app promotes itself, waits for this once it is healthy; get_app and get_deploy_status show it under rollout, with how to preview it. The first call returns the plan with a confirmation code; show it to the person and call again with the code once they agree. No approval is needed: the deploy had it.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive}},
		true, with(routePromote), func(ctx context.Context, c *call, in PromoteIn) (PromoteOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return PromoteOut{}, err
			}
			name, ro := a.app.Name, a.app.Rollout
			if ro == nil {
				return PromoteOut{}, fmt.Errorf("%s isn't deployed blue/green, so there's nothing to promote. Its deploys serve as soon as they're ready", name)
			}
			switch ro.Phase {
			case "ready":
			case "deploying":
				return PromoteOut{}, fmt.Errorf("the new version of %s isn't ready yet. Follow it with get_deploy_status and waitSeconds", name)
			case "failed":
				return PromoteOut{}, fmt.Errorf("the new version of %s isn't healthy, so it can't be promoted: %s",
					name, firstNonEmpty(ro.Message, "see get_app_status"))
			default:
				return PromoteOut{}, fmt.Errorf("no new version of %s is waiting to be promoted", name)
			}
			if ro.CandidateRevision == nil {
				return PromoteOut{}, errors.New("no new version is waiting to be promoted")
			}
			next := *ro.CandidateRevision
			out := PromoteOut{Plan: []string{fmt.Sprintf("Move all of %s's traffic from revision %d to revision %d, at once.", name, ro.LiveRevision, next)}}
			if s, err := spec(a.app); err == nil {
				if d := s.Deploy.BlueGreen.ScaleDownDelaySeconds; d > 0 {
					out.Plan = append(out.Plan, fmt.Sprintf("Revision %d keeps running for %s after, then stops.", ro.LiveRevision, seconds(d)))
				} else {
					out.Plan = append(out.Plan, fmt.Sprintf("Revision %d stops right after.", ro.LiveRevision))
				}
			}
			code := confirmationCode("promote", a.app.ID, fmt.Sprint(ro.LiveRevision), fmt.Sprint(next))
			if in.Confirmation != code {
				out.Status, out.Confirmation, out.Instructions = "needs_confirmation", code, promoteIntro
				if in.Confirmation != "" {
					out.Status = "plan_changed"
					out.Instructions = "A different version is waiting now than the one that code was for, so nothing was promoted. " + promoteIntro
				}
				return out, nil
			}
			if err := c.do(ctx, routePromote, a.params(), nil, map[string]any{"revision": next}, nil); err != nil {
				return PromoteOut{}, err
			}
			return PromoteOut{Status: "promoted", Plan: out.Plan,
				Next: fmt.Sprintf("Revision %d serves now. get_app_status shows how it's doing.", next)}, nil
		})
}

// seconds says a duration in words, in minutes when it's whole minutes.
func seconds(n int32) string {
	if n%60 == 0 {
		if n == 60 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", n/60)
	}
	return fmt.Sprintf("%d seconds", n)
}
