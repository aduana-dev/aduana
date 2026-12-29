package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"aduana/backend/internal/render"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
)

// FleetSize is how much aduana manages while people use it.
type FleetSize struct {
	Clusters       int `json:"clusters"`
	Projects       int `json:"projects"`
	EnvsPerProject int `json:"environmentsPerProject"`
	AppsPerEnv     int `json:"appsPerEnvironment"`
}

func (f FleetSize) Apps() int { return f.Projects * f.EnvsPerProject * f.AppsPerEnv }

type App struct{ ID, Name string }

type Env struct {
	ID, Name    string
	Project     *Project
	ClusterID   string
	Apps        []App
	agent       *Agent
	deployMutex sync.Mutex // One simulated person deploys an environment at a time
}

func (e *Env) path() string { return "/projects/" + e.Project.ID + "/environments/" + e.ID }

type Project struct {
	ID, Name string
	Envs     []*Env
}

// Person is one simulated user: a signed-in session and, for some, a Claude Code connection.
type Person struct {
	Index    int
	Session  string
	MCPToken string
	IP       string
	Projects []*Project // What their team works on
}

// teamPermissions is what a developer's team usually holds on its projects.
var teamPermissions = []string{"app:read", "app:write", "app:delete", "app:deploy", "app:observability", "secret:write"}

// projectsPerTeam is how many projects each team works on, so that permission checks and
// project lists do real work without everyone seeing everything.
const projectsPerTeam = 3

// Seeder fills the throwaway database. People, teams and sessions are written straight to
// the database, because nobody can sign in without an identity provider. Everything else
// goes through the API as an admin, so revisions, bundles and endpoints are exactly what
// aduana itself would have made.
type Seeder struct {
	Base    string
	Pool    *pgxpool.Pool
	HTTP    *http.Client
	Tracker *Tracker
	Log     func(format string, args ...any)

	q        *store.Queries
	admin    *caller
	Agents   []*Agent
	Projects []*Project
	teams    []uuid.UUID
	people   []*Person
}

func (s *Seeder) newUser(ctx context.Context, email, name, role string) (store.User, string, error) {
	u, err := s.q.CreateOIDCUser(ctx, store.CreateOIDCUserParams{Email: email, DisplayName: name,
		OidcIssuer: "http://idp.bench.invalid", OidcSubject: email, Role: &role, IdpGroups: []string{}})
	if err != nil {
		return u, "", err
	}
	token, err := secure.NewToken()
	if err != nil {
		return u, "", err
	}
	_, err = s.q.CreateSession(ctx, store.CreateSessionParams{UserID: u.ID, TokenHash: secure.HashToken(token), ExpiresAt: time.Now().Add(12 * time.Hour)})
	return u, token, err
}

// Fleet creates the clusters with their agents connected, then the projects, environments
// and apps, deploys every environment, and waits until every app has reported its status.
func (s *Seeder) Fleet(ctx context.Context, size FleetSize) error {
	s.q = store.New(s.Pool)
	_, token, err := s.newUser(ctx, "admin@bench.test", "Bench Admin", "admin")
	if err != nil {
		return fmt.Errorf("creating the admin: %w", err)
	}
	s.admin = &caller{base: s.Base, hc: s.HTTP, session: token, ip: "10.255.0.1"}
	if err := s.admin.signIn(ctx); err != nil {
		return fmt.Errorf("signing in as the admin: %w", err)
	}

	s.Log("seeding %d clusters", size.Clusters)
	for i := range size.Clusters {
		if err := s.cluster(ctx, i); err != nil {
			return fmt.Errorf("cluster %d: %w", i+1, err)
		}
	}

	s.Log("seeding %d projects, %d environments and %d apps", size.Projects, size.Projects*size.EnvsPerProject, size.Apps())
	started := time.Now()
	for p := range size.Projects {
		s.Projects = append(s.Projects, &Project{Name: fmt.Sprintf("bench-%03d", p+1)})
	}
	err = parallel(ctx, len(s.Projects), func(ctx context.Context, p int) error { return s.project(ctx, size, p, s.Projects[p]) })
	if err != nil {
		return err
	}
	s.Log("seeded in %s; waiting for every app to report", time.Since(started).Round(time.Second))

	deadline := time.Now().Add(5 * time.Minute)
	for {
		var reported int
		if err := s.Pool.QueryRow(ctx, "SELECT count(*) FROM workload_status").Scan(&reported); err != nil {
			return err
		}
		if reported >= size.Apps() {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("only %d of %d apps reported a status within five minutes", reported, size.Apps())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return s.makeTeams(ctx)
}

func (s *Seeder) cluster(ctx context.Context, i int) error {
	var created struct {
		Cluster struct {
			ID string `json:"id"`
		} `json:"cluster"`
		InstallManifest string `json:"installManifest"`
	}
	name := fmt.Sprintf("bench-%02d", i+1)
	err := s.admin.do(ctx, "POST", "/clusters", map[string]string{"name": name, "baseDomain": fmt.Sprintf("c%02d.bench.test", i+1),
		"gatewayClass": "eg", "gatewayNamespace": "gateway-system", "clusterIssuer": "letsencrypt"}, &created)
	if err != nil {
		return err
	}
	token := ""
	for _, line := range strings.Split(created.InstallManifest, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "token: "); ok {
			token = strings.Trim(v, `"'`)
		}
	}
	if token == "" {
		return errors.New("no token in the install manifest")
	}
	a, err := NewAgent(s.Base, name, s.Tracker)
	if err != nil {
		return err
	}
	if err := a.Enroll(ctx, &caller{base: s.Base, hc: s.HTTP}, token); err != nil {
		return fmt.Errorf("enrolling: %w", err)
	}
	go a.Run(ctx)
	for deadline := time.Now().Add(20 * time.Second); !a.Connected(); {
		if time.Now().After(deadline) {
			return errors.New("the agent didn't connect within 20 seconds")
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.Agents = append(s.Agents, a)

	// Observability on, so its pages ask the agent as they would with a real store. The
	// address is never dialed: the stand-in agent answers the queries itself.
	t := render.DefaultTelemetry()
	t.Enabled = true
	t.Store = render.TelemetryStore{Address: "http://clickhouse.bench.invalid:8123", Database: fmt.Sprintf("bench_%02d", i+1), WriteUser: "obs_writer", ReadUser: "obs_reader"}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	body["writePassword"], body["readPassword"] = "bench-write", "bench-read"
	if err := s.admin.do(ctx, "PUT", "/clusters/"+a.ClusterID+"/telemetry", body, nil); err != nil {
		return fmt.Errorf("turning observability on: %w", err)
	}
	return nil
}

var envNames = []string{"dev", "staging", "qa", "uat", "sandbox", "preview"}

func (s *Seeder) project(ctx context.Context, size FleetSize, p int, project *Project) error {
	var created struct {
		ID string `json:"id"`
	}
	if err := s.admin.do(ctx, "POST", "/projects", map[string]string{"name": project.Name}, &created); err != nil {
		return fmt.Errorf("project %s: %w", project.Name, err)
	}
	project.ID = created.ID
	for e := range size.EnvsPerProject {
		agent := s.Agents[(p*size.EnvsPerProject+e)%len(s.Agents)]
		name := fmt.Sprintf("env-%d", e+1)
		if e < len(envNames) {
			name = envNames[e]
		}
		env := &Env{Name: name, Project: project, ClusterID: agent.ClusterID, agent: agent}
		var made struct {
			ID string `json:"id"`
		}
		if err := s.admin.do(ctx, "POST", "/projects/"+project.ID+"/environments", map[string]string{"name": name, "clusterId": agent.ClusterID}, &made); err != nil {
			return fmt.Errorf("environment %s/%s: %w", project.Name, name, err)
		}
		env.ID = made.ID
		for a := range size.AppsPerEnv {
			app := App{Name: fmt.Sprintf("app-%02d", a+1)}
			var out struct {
				ID string `json:"id"`
			}
			spec := map[string]any{"image": "nginx:1.27", "port": 8080, "variables": map[string]string{"LOG_LEVEL": "info"}}
			if err := s.admin.do(ctx, "POST", env.path()+"/apps", map[string]any{"name": app.Name, "spec": spec}, &out); err != nil {
				return fmt.Errorf("app %s/%s/%s: %w", project.Name, name, app.Name, err)
			}
			app.ID = out.ID
			env.Apps = append(env.Apps, app)
			agent.AddApp(env.ID, app.ID, app.Name)
		}
		if err := s.admin.do(ctx, "POST", env.path()+"/deploy", map[string]string{"message": "first deploy"}, nil); err != nil {
			return fmt.Errorf("deploying %s/%s: %w", project.Name, name, err)
		}
		project.Envs = append(project.Envs, env)
	}
	return nil
}

func (s *Seeder) makeTeams(ctx context.Context) error {
	for first := 0; first < len(s.Projects); first += projectsPerTeam {
		var team uuid.UUID
		err := s.Pool.QueryRow(ctx, `INSERT INTO teams (name, default_permissions) VALUES ($1, $2) RETURNING id`,
			fmt.Sprintf("Team %02d", len(s.teams)+1), teamPermissions).Scan(&team)
		if err != nil {
			return fmt.Errorf("creating a team: %w", err)
		}
		for _, p := range s.Projects[first:min(first+projectsPerTeam, len(s.Projects))] {
			if _, err := s.Pool.Exec(ctx, `INSERT INTO project_teams (project_id, team_id) VALUES ($1, $2)`, p.ID, team); err != nil {
				return fmt.Errorf("giving a team its project: %w", err)
			}
		}
		s.teams = append(s.teams, team)
	}
	return nil
}

// People returns the first n people, creating the ones that don't exist yet. Every
// mcpEvery-th person also has a Claude Code connection that may read and change.
func (s *Seeder) People(ctx context.Context, n, mcpEvery int) ([]*Person, error) {
	from := len(s.people)
	if n <= from {
		return s.people[:n], nil
	}
	made := make([]*Person, n-from)
	err := parallel(ctx, len(made), func(ctx context.Context, k int) error {
		p, err := s.person(ctx, from+k, mcpEvery > 0 && (from+k)%mcpEvery == 0)
		made[k] = p
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("creating people: %w", err)
	}
	s.people = append(s.people, made...)
	return s.people[:n], nil
}

func (s *Seeder) person(ctx context.Context, i int, mcp bool) (*Person, error) {
	u, token, err := s.newUser(ctx, fmt.Sprintf("person-%06d@bench.test", i+1), fmt.Sprintf("Person %d", i+1), "user")
	if err != nil {
		return nil, err
	}
	t := i % len(s.teams)
	team := s.teams[t]
	if _, err := s.Pool.Exec(ctx, `INSERT INTO team_members (team_id, user_id, source) VALUES ($1, $2, 'manual')`, team, u.ID); err != nil {
		return nil, err
	}
	if _, err := s.Pool.Exec(ctx, `INSERT INTO team_member_permissions (team_id, user_id, permission)
		SELECT $1, $2, unnest(default_permissions) FROM teams WHERE id = $1`, team, u.ID); err != nil {
		return nil, err
	}
	n := i + 1
	p := &Person{Index: i, Session: token, IP: fmt.Sprintf("10.%d.%d.%d", n>>16&255, n>>8&255, n&255),
		Projects: s.Projects[t*projectsPerTeam : min((t+1)*projectsPerTeam, len(s.Projects))]}
	if mcp {
		g, err := s.q.CreateOAuthGrant(ctx, store.CreateOAuthGrantParams{UserID: u.ID, ClientIDHash: secure.HashToken("bench"),
			ClientName: "Claude Code (bench)", RedirectUri: "http://127.0.0.1:53682/callback", Scope: "write", ExpiresAt: time.Now().Add(24 * time.Hour)})
		if err != nil {
			return nil, err
		}
		raw, err := secure.NewToken()
		if err != nil {
			return nil, err
		}
		p.MCPToken = "adu_at_" + raw
		err = s.q.CreateOAuthToken(ctx, store.CreateOAuthTokenParams{TokenHash: secure.HashToken(p.MCPToken), GrantID: g.ID, Kind: "access", ExpiresAt: time.Now().Add(12 * time.Hour)})
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

// parallel runs fn for 0..n-1, eight at a time, and returns the first error. The rest stop
// through ctx.
func parallel(ctx context.Context, n int, fn func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
		next  = make(chan int)
	)
	for range min(8, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if err := fn(ctx, i); err != nil {
					once.Do(func() { first = err; cancel() })
				}
			}
		}()
	}
feed:
	for i := range n {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	return first
}
