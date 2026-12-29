package bench

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Load is what every simulated person shares.
type Load struct {
	Base    string
	HTTP    *http.Client // Requests that end
	Stream  *http.Client // Event streams, which don't: no timeout
	Rec     *Recorder
	Tracker *Tracker
}

// user is one simulated person with the web app open.
type user struct {
	*Load
	p    *Person
	c    *caller
	role Role
	v    view
	seq  int

	refetch   chan struct{}
	lastEvent time.Time
}

// RunPeople starts the people and returns when ctx ends and all of them have stopped.
// They arrive spread over arriveOver, so a step doesn't begin with everyone signing in at
// the same instant.
func (l *Load) RunPeople(ctx context.Context, people []*Person, arriveOver time.Duration) {
	var wg sync.WaitGroup
	for _, p := range people {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !sleep(ctx, time.Duration(mrand.Int64N(int64(arriveOver)+1))) {
				return
			}
			var inner sync.WaitGroup
			u := l.newUser(p)
			inner.Add(1)
			go func() { defer inner.Done(); u.run(ctx) }()
			if p.MCPToken != "" {
				inner.Add(1)
				go func() { defer inner.Done(); l.runMCP(ctx, p, u.v) }()
			}
			inner.Wait()
		}()
	}
	wg.Wait()
}

func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (l *Load) newUser(p *Person) *user {
	i := p.Index
	project := p.Projects[(i/7)%len(p.Projects)]
	env := project.Envs[(i/3)%len(project.Envs)]
	other := project.Envs[(i/3+1)%len(project.Envs)]
	return &user{Load: l, p: p, role: roleOf(i), refetch: make(chan struct{}, 1),
		c: &caller{base: l.Base, hc: l.HTTP, session: p.Session, ip: p.IP},
		v: view{project: project, env: env, other: other, app: env.Apps[i%len(env.Apps)]}}
}

// call sends one request and records it.
func (u *user) call(ctx context.Context, name, method, path string, body any, okStatus ...int) error {
	started := time.Now()
	err := u.c.do(ctx, method, path, body, nil)
	if ctx.Err() != nil {
		return ctx.Err() // The step ended under the request; it says nothing about the backend
	}
	for _, s := range okStatus {
		if statusOf(err) == s {
			err = nil
		}
	}
	u.Rec.Observe(name, method != http.MethodGet, time.Since(started), err)
	return err
}

func (u *user) run(ctx context.Context) {
	// Opening the app: who am I, then the page's first reads.
	started := time.Now()
	err := u.c.signIn(ctx)
	if ctx.Err() != nil {
		return
	}
	u.Rec.Observe("GET /auth/me", false, time.Since(started), err)
	if err != nil {
		// Without a session nothing else can work. Keep trying, as someone reloading would.
		for err != nil {
			if !sleep(ctx, 5*time.Second) {
				return
			}
			started = time.Now()
			err = u.c.signIn(ctx)
			u.Rec.Observe("GET /auth/me", false, time.Since(started), err)
		}
	}
	_ = u.call(ctx, "GET projects", "GET", "/projects", nil)

	var wg sync.WaitGroup
	start := func(fn func()) { wg.Add(1); go func() { defer wg.Done(); fn() }() }
	polls := canvasPolls
	switch u.role {
	case Observability:
		polls = observabilityPolls
	case PanelOpen:
		polls = append(append([]poll{}, canvasPolls...), panelPolls...)
		start(func() { u.watchLogs(ctx) })
	case Editor:
		start(func() { u.edit(ctx) })
	}
	if u.role != Observability {
		start(func() { u.events(ctx) })
		start(func() { u.refetchOnEvents(ctx) })
	}
	for _, p := range polls {
		start(func() { u.poll(ctx, p) })
	}
	// The web app reads its session again every so often (lib/auth.ts).
	start(func() {
		u.poll(ctx, poll{name: "GET /auth/me", every: 60 * time.Second, path: func(*view) string { return "/auth/me" }})
	})
	wg.Wait()
}

// poll repeats one request on its own clock. The first one goes out at once, as on a page
// load; later ones keep to the schedule, and how late the generator itself was in sending
// is recorded, so a busy benchmark machine shows up as lag instead of as backend latency.
func (u *user) poll(ctx context.Context, p poll) {
	path := p.path(&u.v)
	next := time.Now()
	for {
		u.Rec.Lag(time.Since(next))
		_ = u.call(ctx, p.name, "GET", path, nil)
		// A browser doesn't stack requests behind a slow one: it skips the ticks it missed.
		next = next.Add(p.every)
		for now := time.Now(); next.Before(now); {
			next = next.Add(p.every)
		}
		if !sleep(ctx, time.Until(next)) {
			return
		}
	}
}

// events holds the canvas's live stream. Each "changed" makes the canvas read its apps
// again, and tells how long the news took since the agent sent the status.
func (u *user) events(ctx context.Context) {
	for ctx.Err() == nil {
		err := u.stream(ctx, "/api/v1"+u.v.env.path()+"/events", "GET events (connect)", func(line string) {
			if line != "data: changed" {
				return
			}
			now := time.Now()
			if sent := u.Tracker.Last(u.v.env.ID); sent.After(u.lastEvent) {
				u.Rec.EventDelay(now.Sub(sent))
			}
			u.lastEvent = now
			select {
			case u.refetch <- struct{}{}:
			default:
			}
		})
		if ctx.Err() != nil {
			return
		}
		_ = err
		u.Rec.StreamDropped()
		sleep(ctx, 3*time.Second) // EventSource's own retry delay
	}
}

func (u *user) refetchOnEvents(ctx context.Context) {
	path := u.v.env.path() + "/apps"
	for {
		select {
		case <-ctx.Done():
			return
		case <-u.refetch:
			_ = u.call(ctx, "GET apps (on event)", "GET", path, nil)
		}
	}
}

// stream opens a server-sent event stream and hands each line to onLine until it ends.
// The time to the response's headers is recorded under name.
func (u *user) stream(ctx context.Context, path, name string, onLine func(string)) error {
	req, err := u.c.request(ctx, "GET", path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	started := time.Now()
	res, err := u.Stream.Do(req)
	if err == nil && res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		res.Body.Close()
		err = &apiError{Status: res.StatusCode, Body: string(raw)}
	}
	if ctx.Err() != nil {
		if err == nil {
			res.Body.Close()
		}
		return ctx.Err()
	}
	u.Rec.Observe(name, false, time.Since(started), err)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		onLine(sc.Text())
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return errors.New("the stream ended")
}

// watchLogs opens the app's live logs for a while, every so often.
func (u *user) watchLogs(ctx context.Context) {
	if !sleep(ctx, time.Duration(mrand.Int64N(int64(logsEvery)))) {
		return
	}
	for {
		viewCtx, stop := context.WithTimeout(ctx, logsFor)
		opened, first := time.Now(), false
		_ = u.stream(viewCtx, "/api/v1"+u.v.appPath()+"/logs", "GET logs (connect)", func(line string) {
			if !first && strings.HasPrefix(line, "data:") {
				first = true
				u.Rec.Observe("GET logs (first line)", false, time.Since(opened), nil)
			}
		})
		stop()
		if ctx.Err() != nil {
			return
		}
		if !first {
			u.Rec.Observe("GET logs (first line)", false, time.Since(opened), errors.New("no log line arrived"))
		}
		if !sleep(ctx, logsEvery-logsFor) {
			return
		}
	}
}

// edit is a person changing things: a variable, the layout, and a deploy now and then.
func (u *user) edit(ctx context.Context) {
	var wg sync.WaitGroup
	loop := func(every time.Duration, fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !sleep(ctx, time.Duration(mrand.Int64N(int64(every)))) {
				return
			}
			for {
				fn()
				if !sleep(ctx, every) {
					return
				}
			}
		}()
	}
	loop(editVariablesEvery, func() {
		u.seq++
		body := map[string]any{"set": []map[string]any{{"name": "BENCH_SETTING", "value": fmt.Sprintf("%d-%d", u.p.Index, u.seq)}}}
		_ = u.call(ctx, "PATCH variables", "PATCH", u.v.appPath()+"/variables", body)
	})
	loop(editLayoutEvery, func() {
		positions := map[string]any{u.v.app.ID: map[string]float64{"x": float64(mrand.IntN(2000)), "y": float64(mrand.IntN(1200))}}
		_ = u.call(ctx, "PUT layout", "PUT", u.v.env.path()+"/layout", map[string]any{"positions": positions})
	})
	loop(deployEvery, func() {
		// Nothing to deploy, or someone else's deploy still running, answers 409: the
		// backend working as designed.
		_ = u.call(ctx, "POST deploy (environment)", "POST", u.v.env.path()+"/deploy", map[string]string{"message": "bench"}, http.StatusConflict)
	})
	wg.Wait()
}
