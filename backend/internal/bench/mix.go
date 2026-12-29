package bench

import "time"

// This file is the load model: who the simulated people are and what each of them asks
// the backend for, and how often. The intervals are the web app's own; each line names
// the file its interval comes from, so the table can be kept in step with the UI.

// Role is what a person has open.
type Role int

const (
	Viewer        Role = iota // The canvas of one environment
	PanelOpen                 // The canvas with an app's panel open on Deployments
	Observability             // The Observability view, following logs
	Editor                    // The canvas, saving changes and deploying now and then
)

func (r Role) String() string {
	return [...]string{"Canvas", "App panel open", "Observability", "Editing"}[r]
}

// roleOf spreads the roles over people: of every ten, six watch a canvas, two have an app
// panel open, one is in Observability and one is editing.
func roleOf(i int) Role {
	switch i % 10 {
	case 6, 7:
		return PanelOpen
	case 8:
		return Observability
	case 9:
		return Editor
	}
	return Viewer
}

// RoleShares describes roleOf for the report.
var RoleShares = []struct {
	Role  Role
	Share int
}{{Viewer, 60}, {PanelOpen, 20}, {Observability, 10}, {Editor, 10}}

// MCPEvery is how many people share one Claude Code connection among them: one in ten
// also has one.
const MCPEvery = 10

// poll is one request the web app repeats while a page is open.
type poll struct {
	name   string
	every  time.Duration
	path   func(v *view) string
	source string
}

// view is what one person is looking at.
type view struct {
	project *Project
	env     *Env
	other   *Env // Another environment of the project, whose health dot the header shows
	app     App
}

func (v *view) appPath() string { return v.env.path() + "/apps/" + v.app.ID }

var canvasPolls = []poll{
	{"GET apps", 15 * time.Second, func(v *view) string { return v.env.path() + "/apps" }, "pages/canvas.tsx: a safety net beside live events"},
	{"GET requests", 5 * time.Second, func(v *view) string { return v.env.path() + "/requests" }, "pages/canvas.tsx: deploys waiting for approval"},
	{"GET environments", 15 * time.Second, func(v *view) string { return "/projects/" + v.project.ID + "/environments" }, "pages/canvas.tsx: the environment picker"},
	{"GET apps (other environment)", 60 * time.Second, func(v *view) string { return v.other.path() + "/apps" }, "pages/canvas.tsx: other environments' health dots"},
	{"GET activity", 30 * time.Second, func(v *view) string { return "/projects/" + v.project.ID + "/activity" }, "components/activity-panel.tsx"},
}

var panelPolls = []poll{
	{"GET deployments", 3 * time.Second, func(v *view) string { return v.appPath() + "/deployments" }, "components/app-inspector.tsx: the Deployments tab"},
}

var observabilityPolls = []poll{
	{"GET observability status", 30 * time.Second, func(v *view) string { return v.env.path() + "/observability/status" }, "pages/project-observability.tsx"},
	{"GET observability red", 15 * time.Second, func(v *view) string { return v.env.path() + "/observability/red?range=15m&by=app" }, "components/observability.tsx: the request charts"},
	{"GET observability deployments", 15 * time.Second, func(v *view) string { return v.env.path() + "/observability/deployments?range=15m" }, "components/observability.tsx: deploy markers"},
	{"GET observability usage", 15 * time.Second, func(v *view) string { return v.env.path() + "/observability/usage?range=15m" }, "components/observability.tsx: CPU, memory, network"},
	{"GET observability logs", 4 * time.Second, func(v *view) string { return v.env.path() + "/observability/logs?range=15m&limit=200" }, "components/observability.tsx: following logs"},
	{"GET alerts", 30 * time.Second, func(v *view) string { return v.env.path() + "/alerts" }, "components/alerts.tsx"},
	{"GET apps", 60 * time.Second, func(v *view) string { return v.env.path() + "/apps" }, "pages/canvas.tsx: the environment's health dot"},
}

// What an editor does besides watching the canvas. These aren't the UI's timers but how
// often a busy person does each thing.
const (
	editVariablesEvery = time.Minute
	editLayoutEvery    = 45 * time.Second
	deployEvery        = 10 * time.Minute
	// Someone with an app panel open looks at live logs for a while, now and then.
	logsEvery = 90 * time.Second
	logsFor   = 20 * time.Second
	// A Claude Code connection works in bursts: a handful of tool calls a few seconds
	// apart, then quiet while the person reads.
	mcpBurstEvery = time.Minute
	mcpCallGap    = 3 * time.Second
	// One burst in this many also changes something.
	mcpWriteEvery = 5
)

// untimed are requests that take seconds by design, so their latency says nothing about
// the backend's health. Their errors still count.
var untimed = map[string]bool{
	"MCP get_app_status":    true, // Reads the live log tail for up to 3 s
	"GET logs (first line)": true, // Waits for the app's next line
}
