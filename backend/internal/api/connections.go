package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Connections are how people edit network policies on the canvas: one app may call another,
// or a named destination, on some ports. Both apps' rules change in one transaction, so a
// connection is never saved half open. Like any setting, it waits for a deploy.

type connectionRequest struct {
	From        uuid.UUID           `json:"from"`                  // The app that calls
	To          uuid.UUID           `json:"to,omitempty"`          // The app it calls
	Destination string              `json:"destination,omitempty"` // Or the named destination it calls
	Ports       []render.PolicyPort `json:"ports"`                 // None is every port
}

// setConnection lets an app call another app or a destination on exactly the ports given.
func (s *Server) setConnection(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req connectionRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if (req.To == uuid.Nil) == (req.Destination == "") {
		s.fail(w, r, badRequest("choose the app or the destination to call"))
		return
	}
	if req.To == req.From {
		s.fail(w, r, badRequest("an app doesn't need a rule to call itself"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "app.connect", TargetType: "app", TargetID: req.From.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		c, err := s.lockConnections(ctx, q, env)
		if err != nil {
			return err
		}
		from, err := c.app(req.From)
		if err != nil {
			return err
		}
		if req.Destination != "" {
			peer := render.Peer{Kind: render.PeerDestination, Destination: req.Destination, Ports: req.Ports}
			if err := checkNetworkRefs(ctx, q, env, from.Name, render.NetworkSpec{Egress: []render.PolicyRule{{Peers: []render.Peer{peer}}}}); err != nil {
				return err
			}
			note(ev, "app", from.Name)
			note(ev, "destination", req.Destination)
			note(ev, "ports", req.Ports)
			return c.save(ctx, ev, from.Name, func(n *render.NetworkSpec) {
				rest, _ := c.env.WithoutNode(n.Egress, "dest:"+req.Destination, "out", nil)
				n.Egress = append(rest, render.PolicyRule{Peers: []render.Peer{peer}})
			})
		}
		to, err := c.app(req.To)
		if err != nil {
			return err
		}
		note(ev, "app", from.Name)
		note(ev, "to", to.Name)
		note(ev, "ports", req.Ports)
		if err := c.save(ctx, ev, from.Name, func(n *render.NetworkSpec) {
			n.Egress = c.env.Allow(n.Egress, to, req.Ports, c.others(from.Name))
		}); err != nil {
			return err
		}
		return c.save(ctx, ev, to.Name, func(n *render.NetworkSpec) {
			n.Ingress = c.env.Allow(n.Ingress, from, req.Ports, c.others(to.Name))
		})
	})
	s.finishSpecPart(w, r, err)
}

// removeConnection takes back what lets an app call another one, on both sides, or what an
// app's own rules allow with something outside the environment. The query names either from
// and to, or app, node and direction, as the canvas has them.
func (s *Server) removeConnection(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := r.URL.Query()
	first, node, direction := v.Get("from"), v.Get("node"), v.Get("direction")
	outside := node != ""
	if outside {
		first = v.Get("app")
	}
	id, err := uuid.Parse(first)
	var target uuid.UUID
	if err == nil && !outside {
		target, err = uuid.Parse(v.Get("to"))
	}
	if err != nil || outside && direction != "in" && direction != "out" {
		s.fail(w, r, badRequest("name the two ends of the connection to remove"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "app.disconnect", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		c, err := s.lockConnections(ctx, q, env)
		if err != nil {
			return err
		}
		from, err := c.app(id)
		if err != nil {
			return err
		}
		note(ev, "app", from.Name)
		if !outside {
			to, err := c.app(target)
			if err != nil {
				return err
			}
			note(ev, "to", to.Name)
			if err := c.save(ctx, ev, from.Name, func(n *render.NetworkSpec) { n.Egress = c.env.Disallow(n.Egress, to, c.others(from.Name)) }); err != nil {
				return err
			}
			return c.save(ctx, ev, to.Name, func(n *render.NetworkSpec) { n.Ingress = c.env.Disallow(n.Ingress, from, c.others(to.Name)) })
		}
		note(ev, "node", node)
		note(ev, "direction", direction)
		observed, err := s.observedPolicies(ctx, q, env)
		if err != nil {
			return err
		}
		found := false
		if err := c.save(ctx, ev, from.Name, func(n *render.NetworkSpec) {
			if direction == "in" {
				n.Ingress, found = c.env.WithoutNode(n.Ingress, node, direction, observed)
			} else {
				n.Egress, found = c.env.WithoutNode(n.Egress, node, direction, observed)
			}
		}); err != nil {
			return err
		}
		if !found {
			return conflict(from.Name + " has no rule of its own for this, so there's nothing to remove")
		}
		return nil
	})
	s.finishSpecPart(w, r, err)
}

// connections are an environment's apps with their latest settings, locked for an edit that
// touches more than one of them.
type connections struct {
	s    *Server
	q    *store.Queries
	row  store.Environment
	env  render.Environment
	apps []render.App
	rows map[string]store.App // By name
}

func (s *Server) lockConnections(ctx context.Context, q *store.Queries, env store.Environment) (*connections, error) {
	// The environment first, as deploys do, so two edits of the same pair can't deadlock.
	if _, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID}); err != nil {
		return nil, err
	}
	rows, err := q.EnvironmentAppsForUpdate(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	c := &connections{s: s, q: q, row: env, env: render.Environment{ID: env.ID.String(), Namespace: env.Namespace, Name: env.Name}, rows: map[string]store.App{}}
	for _, a := range rows {
		spec, err := latestSpec(ctx, q, a.ID, a.LatestRevision)
		if err != nil {
			return nil, err
		}
		spec.Normalize()
		c.rows[a.Name] = a
		c.apps = append(c.apps, render.App{ID: a.ID.String(), Name: a.Name, Spec: spec})
	}
	return c, nil
}

func (c *connections) app(id uuid.UUID) (render.App, error) {
	for _, a := range c.apps {
		if a.ID == id.String() {
			return a, nil
		}
	}
	return render.App{}, errNotFound
}

func (c *connections) others(name string) []render.App {
	out := make([]render.App, 0, len(c.apps))
	for _, a := range c.apps {
		if a.Name != name {
			out = append(out, a)
		}
	}
	return out
}

// save makes a revision of one app with its rules changed, unless they stay the same. The
// audit event names each revision made.
func (c *connections) save(ctx context.Context, ev *audit.Event, name string, change func(*render.NetworkSpec)) error {
	row := c.rows[name]
	spec, err := latestSpec(ctx, c.q, row.ID, row.LatestRevision)
	if err != nil {
		return err
	}
	spec.Normalize()
	before, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	change(&spec.Network)
	spec.Network.Ingress, spec.Network.Egress = c.env.WithoutElsewhere(spec.Network.Ingress), c.env.WithoutElsewhere(spec.Network.Egress)
	if err := c.s.checkSpec(ctx, c.q, c.row, row.ID, &spec); err != nil {
		return err
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	if bytes.Equal(raw, before) {
		return nil
	}
	number := row.LatestRevision + 1
	if row.ID.String() == ev.TargetID {
		note(ev, "revision", number)
	} else {
		note(ev, "otherRevision", fmt.Sprintf("%s %d", name, number))
	}
	return newRevision(ctx, c.q, row.ID, number, raw, sessionFrom(ctx).UserID)
}
