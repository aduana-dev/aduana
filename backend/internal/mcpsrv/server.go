// Package mcpsrv holds aduana's MCP tools. Tools never reach the database: each calls
// aduana's REST routes through a Backend, as the person who allowed the MCP client, so
// permissions, validation and the audit log are the web app's own.
package mcpsrv

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Request is one REST call. Route is the route's "METHOD /path" key, with {name}
// placeholders filled from Params.
type Request struct {
	Route  string
	Params map[string]string
	Query  url.Values
	Body   any
}

type Response struct {
	Status int
	Body   []byte
}

// Identity is who a connection acts as.
type Identity struct {
	Name           string
	Email          string
	Role           string
	Client         string
	CanChange      bool
	ConnectionEnds time.Time
	Access         any
	URL            string
}

// Backend is the part of the API server the tools use.
type Backend interface {
	Call(ctx context.Context, token *auth.TokenInfo, r Request) Response
	Identity(ctx context.Context, token *auth.TokenInfo) (Identity, error)
}

// Servers holds one MCP server per kind of connection: a read-only connection never
// lists a tool that changes something, other than the ones that send feedback.
type Servers struct {
	Read  *mcp.Server
	Write *mcp.Server
}

// toolDef is one tool, the routes it calls, and whether it changes anything.
type toolDef struct {
	name   string
	write  bool // Only for connections that may make changes
	routes []string
	add    func(*mcp.Server, Backend)
}

var registry []toolDef

// Routes maps every route a tool calls to whether that tool is only for connections that may
// make changes. The API's tests check that each one is marked for MCP, and no more.
func Routes() map[string]bool {
	out := map[string]bool{}
	for _, t := range registry {
		for _, r := range t.routes {
			out[r] = out[r] || t.write
		}
	}
	return out
}

// ToolNames lists the tools every connection gets, or the ones only connections that may
// make changes get.
func ToolNames(write bool) []string {
	var out []string
	for _, t := range registry {
		if t.write == write {
			out = append(out, t.name)
		}
	}
	return out
}

func New(b Backend, instructions string) *Servers {
	impl := &mcp.Implementation{Name: "aduana", Title: "aduana", Version: "1.0.0"}
	read := mcp.NewServer(impl, &mcp.ServerOptions{Instructions: instructions})
	write := mcp.NewServer(impl, &mcp.ServerOptions{Instructions: instructions})
	for _, t := range registry {
		if !t.write {
			t.add(read, b)
		}
		t.add(write, b)
	}
	return &Servers{Read: read, Write: write}
}

// define registers a tool. h gets a call bound to the connection and the typed input.
func define[In, Out any](t *mcp.Tool, write bool, routes []string, h func(ctx context.Context, c *call, in In) (Out, error)) {
	register(t, !write, write, routes, h)
}

// defineFeedback registers a tool that sends feedback: it changes something, yet every
// connection gets it, read-only ones too. The API lets those reach only feedback's routes.
func defineFeedback[In, Out any](t *mcp.Tool, routes []string, h func(ctx context.Context, c *call, in In) (Out, error)) {
	register(t, false, false, routes, h)
}

func register[In, Out any](t *mcp.Tool, readOnly, write bool, routes []string, h func(ctx context.Context, c *call, in In) (Out, error)) {
	if t.Annotations == nil {
		t.Annotations = &mcp.ToolAnnotations{}
	}
	t.Annotations.ReadOnlyHint = readOnly
	closed := false
	t.Annotations.OpenWorldHint = &closed
	registry = append(registry, toolDef{name: t.Name, write: write, routes: routes, add: func(s *mcp.Server, b Backend) {
		mcp.AddTool(s, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
			c := &call{b: b, token: req.Extra.TokenInfo, routes: routes}
			out, err := h(ctx, c, in)
			return nil, out, err
		})
	}})
}

// call is one tool call's access to the API.
type call struct {
	b      Backend
	token  *auth.TokenInfo
	routes []string // The tool's declared routes; calling another is a bug
}

// apiError is a refusal from the API, in its own words.
type apiError struct {
	status  int
	message string
	body    []byte // The whole response, for refusals that carry more than a message
}

// code is the refusal's machine-readable reason, such as plan_changed.
func (e *apiError) code() string {
	var b struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(e.body, &b)
	return b.Error.Code
}

func (e *apiError) Error() string {
	switch e.status {
	case http.StatusNotFound:
		return "Not found: " + e.message
	case http.StatusForbidden:
		return "Not allowed: " + e.message
	case http.StatusConflict:
		return "Conflict: " + e.message
	case http.StatusServiceUnavailable:
		return "Unavailable: " + e.message
	}
	return e.message
}

func (c *call) do(ctx context.Context, route string, params map[string]string, query url.Values, body, out any) error {
	declared := false
	for _, r := range c.routes {
		declared = declared || r == route
	}
	if !declared {
		return fmt.Errorf("internal error: tool calls undeclared route %s", route)
	}
	res := c.b.Call(ctx, c.token, Request{Route: route, Params: params, Query: query, Body: body})
	if res.Status < 200 || res.Status > 299 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(res.Body, &e)
		msg := e.Error.Message
		if msg == "" {
			msg = http.StatusText(res.Status)
		}
		return &apiError{status: res.Status, message: msg, body: res.Body}
	}
	if out == nil || len(res.Body) == 0 {
		return nil
	}
	return json.Unmarshal(res.Body, out)
}

func (c *call) get(ctx context.Context, route string, params map[string]string, query url.Values, out any) error {
	return c.do(ctx, route, params, query, nil, out)
}

// match finds a name among candidates: by ID, then exactly, then ignoring case.
func match(want string, ids, names []string) (int, bool) {
	want = strings.TrimSpace(want)
	for i := range ids {
		if ids[i] == want {
			return i, true
		}
	}
	for i := range names {
		if names[i] == want {
			return i, true
		}
	}
	for i := range names {
		if strings.EqualFold(names[i], want) {
			return i, true
		}
	}
	return 0, false
}

func notFound(kind, want string, names []string) error {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	if len(sorted) > 30 {
		sorted = append(sorted[:30], "…")
	}
	if len(sorted) == 0 {
		return fmt.Errorf("no %s named %q, and there are none you can see", kind, want)
	}
	return fmt.Errorf("no %s named %q. These exist: %s", kind, want, strings.Join(sorted, ", "))
}
