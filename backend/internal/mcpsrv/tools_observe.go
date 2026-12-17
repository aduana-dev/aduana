package mcpsrv

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Routes the debug tools call.
const (
	routeLogsTail    = "GET /projects/{projectID}/environments/{environmentID}/apps/{appID}/logs/tail"
	routeObsStatus   = "GET /projects/{projectID}/environments/{environmentID}/observability/status"
	routeObsRed      = "GET /projects/{projectID}/environments/{environmentID}/observability/red"
	routeObsLogs     = "GET /projects/{projectID}/environments/{environmentID}/observability/logs"
	routeObsTraces   = "GET /projects/{projectID}/environments/{environmentID}/observability/traces"
	routeObsTrace    = "GET /projects/{projectID}/environments/{environmentID}/observability/traces/{traceID}"
	routeAlerts      = "GET /projects/{projectID}/environments/{environmentID}/alerts"
	routeAcknowledge = "POST /projects/{projectID}/environments/{environmentID}/alerts/{alertID}/acknowledge"
)

// API shapes.

type apiObsStatus struct {
	Enabled   bool `json:"enabled"`
	Connected bool `json:"connected"`
	Signals   struct {
		Traces  bool `json:"traces"`
		Logs    bool `json:"logs"`
		Metrics bool `json:"metrics"`
	} `json:"signals"`
}

type apiLogLine struct {
	Time     time.Time `json:"time"`
	AppID    string    `json:"appId"`
	Instance string    `json:"instance"`
	Severity string    `json:"severity"`
	Body     string    `json:"body"`
	TraceID  string    `json:"traceId"`
}

type apiTailLine struct {
	Instance string `json:"instance"`
	Text     string `json:"text"`
	Time     string `json:"time"`
}

type apiRedStats struct {
	Key      string   `json:"key"`
	Requests uint64   `json:"requests"`
	Errors   uint64   `json:"errors"`
	P50      *float64 `json:"p50"`
	P95      *float64 `json:"p95"`
	P99      *float64 `json:"p99"`
}

type apiAlertRow struct {
	ID             string     `json:"id"`
	AppID          string     `json:"appId"`
	Kind           string     `json:"kind"`
	Threshold      float64    `json:"threshold"`
	WindowMinutes  int        `json:"windowMinutes"`
	Value          float64    `json:"value"`
	Peak           float64    `json:"peak"`
	OpenedAt       time.Time  `json:"openedAt"`
	ResolvedAt     *time.Time `json:"resolvedAt"`
	AcknowledgedAt *time.Time `json:"acknowledgedAt"`
	RuleName       string     `json:"ruleName"`
	Measure        string     `json:"measure"`
	Comparison     string     `json:"comparison"`
}

// Inputs.

type LogsIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app"`
	Lines       int    `json:"lines,omitempty" jsonschema:"how many of the latest lines; default 100, at most 500"`
	Source      string `json:"source,omitempty" jsonschema:"auto (default), live (straight from the running instances) or stored (kept by the cluster's observability, survives restarts)"`
}

type SearchLogsIn struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	App         string   `json:"app,omitempty" jsonschema:"one app; empty searches every app in the environment"`
	Text        string   `json:"text,omitempty" jsonschema:"words the line contains"`
	Levels      []string `json:"levels,omitempty" jsonschema:"any of trace, debug, info, warn, error, fatal, unknown"`
	Fields      []string `json:"fields,omitempty" jsonschema:"filters on JSON or logfmt fields: key=value, or key!=value; at most 8"`
	TraceID     string   `json:"traceId,omitempty" jsonschema:"only the lines of one request"`
	Range       string   `json:"range,omitempty" jsonschema:"15m, 1h (default), 3h, 24h or 7d"`
	Limit       int      `json:"limit,omitempty" jsonschema:"lines to return, newest first; default 50, at most 200"`
}

type MetricsIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app,omitempty" jsonschema:"one app; empty covers every app in the environment"`
	Range       string `json:"range,omitempty" jsonschema:"15m, 1h (default), 3h, 24h or 7d"`
	By          string `json:"by,omitempty" jsonschema:"split by route (default), status or app"`
}

type TracesIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	App         string `json:"app,omitempty"`
	Text        string `json:"text,omitempty" jsonschema:"words in the request's name or route"`
	ErrorsOnly  bool   `json:"errorsOnly,omitempty"`
	MinMs       int    `json:"minMs,omitempty" jsonschema:"only requests that took at least this many milliseconds"`
	Sort        string `json:"sort,omitempty" jsonschema:"newest (default), oldest, slowest or fastest"`
	Range       string `json:"range,omitempty" jsonschema:"15m, 1h (default), 3h, 24h or 7d"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 20, at most 50"`
}

type TraceIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	TraceID     string `json:"traceId" jsonschema:"32 hex characters, from list_traces or a log line"`
	At          string `json:"at,omitempty" jsonschema:"when the request happened (RFC 3339), which makes the lookup faster"`
}

type AlertIn struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	AlertID     string `json:"alertId" jsonschema:"from list_alerts"`
}

// Outputs.

type LogLineOut struct {
	Time     string `json:"time,omitempty"`
	App      string `json:"app,omitempty"`
	Instance string `json:"instance,omitempty"`
	Level    string `json:"level,omitempty"`
	Text     string `json:"text"`
	TraceID  string `json:"traceId,omitempty"`
}

type LogsOut struct {
	Source string       `json:"source" jsonschema:"where the lines came from: live or stored"`
	Lines  []LogLineOut `json:"lines" jsonschema:"oldest first"`
	Note   string       `json:"note,omitempty"`
}

type RedOut struct {
	Key          string   `json:"key,omitempty"`
	Requests     uint64   `json:"requests"`
	Errors       uint64   `json:"errors"`
	ErrorPercent float64  `json:"errorPercent"`
	P50ms        *float64 `json:"p50ms,omitempty"`
	P95ms        *float64 `json:"p95ms,omitempty"`
	P99ms        *float64 `json:"p99ms,omitempty"`
}

type MetricsOut struct {
	Range   string   `json:"range"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	Total   *RedOut  `json:"total" jsonschema:"every request in the range; empty when there were none"`
	By      string   `json:"by"`
	Groups  []RedOut `json:"groups"`
	Worst   string   `json:"worstPeriod,omitempty" jsonschema:"the step with the highest error rate, when there were errors"`
	Comment string   `json:"comment,omitempty"`
}

type TraceSummaryOut struct {
	TraceID    string  `json:"traceId"`
	Time       string  `json:"time"`
	App        string  `json:"app"`
	Request    string  `json:"request"`
	Status     string  `json:"status"`
	Error      bool    `json:"error"`
	DurationMs float64 `json:"durationMs"`
}

type TracesOut struct {
	Traces []TraceSummaryOut `json:"traces" jsonschema:"in the sort asked for, newest first by default"`
	More   bool              `json:"more"`
}

type SpanOut struct {
	Name       string            `json:"name"`
	App        string            `json:"app,omitempty"`
	Kind       string            `json:"kind"`
	Depth      int               `json:"depth"`
	StartMs    float64           `json:"startMs" jsonschema:"milliseconds after the request began"`
	DurationMs float64           `json:"durationMs"`
	Error      bool              `json:"error,omitempty"`
	Message    string            `json:"message,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

type TraceOut struct {
	TraceID   string    `json:"traceId"`
	Spans     []SpanOut `json:"spans" jsonschema:"in order, each indented by depth under its parent"`
	Truncated bool      `json:"truncated,omitempty"`
}

type AlertOut struct {
	ID           string    `json:"id"`
	App          string    `json:"app"`
	What         string    `json:"what"`
	Open         bool      `json:"open"`
	Acknowledged bool      `json:"acknowledged"`
	OpenedAt     time.Time `json:"openedAt"`
	ResolvedAt   string    `json:"resolvedAt,omitempty"`
}

type AlertsOut struct {
	Observed bool       `json:"observed" jsonschema:"whether the cluster sends request metrics; without them no alert can open"`
	Alerts   []AlertOut `json:"alerts" jsonschema:"open ones first, then those resolved in the last 7 days"`
}

type AppStatusOut struct {
	App          string        `json:"app"`
	State        string        `json:"state"`
	Problem      string        `json:"problem,omitempty"`
	Instances    []apiInstance `json:"instances,omitempty"`
	Stopped      bool          `json:"stopped,omitempty"`
	Deployed     string        `json:"deployed" jsonschema:"which revision runs, and whether newer changes wait"`
	LastDeploy   *DeploySumOut `json:"lastDeploy,omitempty"`
	LatestBuild  *apiBuild     `json:"latestBuild,omitempty"`
	OpenAlerts   []AlertOut    `json:"openAlerts,omitempty"`
	RecentErrors []LogLineOut  `json:"recentErrors,omitempty" jsonschema:"the latest error lines, or the latest lines when levels aren't known"`
	Notes        []string      `json:"notes,omitempty"`
}

type DeploySumOut struct {
	Status     string    `json:"status"`
	FailedStep *StepOut  `json:"failedStep,omitempty"`
	Steps      []StepOut `json:"steps,omitempty"`
}

// Helpers.

func ms(seconds *float64) *float64 {
	if seconds == nil {
		return nil
	}
	v := float64(int(*seconds*1000*10)) / 10
	return &v
}

func redOut(s apiRedStats, names map[string]string) RedOut {
	o := RedOut{Key: s.Key, Requests: s.Requests, Errors: s.Errors, P50ms: ms(s.P50), P95ms: ms(s.P95), P99ms: ms(s.P99)}
	if n, ok := names[s.Key]; ok {
		o.Key = n
	}
	if s.Requests > 0 {
		o.ErrorPercent = float64(int(float64(s.Errors)/float64(s.Requests)*1000)) / 10
	}
	return o
}

func appNames(all apiApps) map[string]string {
	out := map[string]string{}
	for _, a := range all.Apps {
		out[a.ID] = a.Name
	}
	return out
}

func alertWhat(a apiAlertRow) string {
	switch a.Kind {
	case "errors":
		return fmt.Sprintf("errors: %.1f%% of requests failed over %d min (threshold %.1f%%, peak %.1f%%)", a.Value, a.WindowMinutes, a.Threshold, a.Peak)
	case "duration":
		return fmt.Sprintf("slow requests: p95 %.0f ms over %d min (threshold %.0f ms, peak %.0f ms)", a.Value, a.WindowMinutes, a.Threshold, a.Peak)
	case "traffic":
		return fmt.Sprintf("traffic stopped: no requests for %d min", a.WindowMinutes)
	case "storage":
		return fmt.Sprintf("storage: a volume is %.0f%% full (threshold %.0f%%, peak %.0f%%)", a.Value, a.Threshold, a.Peak)
	case "memory":
		return fmt.Sprintf("memory: %.0f%% of the limits for %d min (threshold %.0f%%, peak %.0f%%)", a.Value, a.WindowMinutes, a.Threshold, a.Peak)
	case "cpu":
		return fmt.Sprintf("cpu: %.0f%% of the requests for %d min (threshold %.0f%%, peak %.0f%%)", a.Value, a.WindowMinutes, a.Threshold, a.Peak)
	}
	return fmt.Sprintf("%s: %s %s %.2f (now %.2f, peak %.2f) over %d min", a.RuleName, a.Measure, a.Comparison, a.Threshold, a.Value, a.Peak, a.WindowMinutes)
}

func alertOut(a apiAlertRow, names map[string]string) AlertOut {
	o := AlertOut{ID: a.ID, App: names[a.AppID], What: alertWhat(a), Open: a.ResolvedAt == nil, Acknowledged: a.AcknowledgedAt != nil, OpenedAt: a.OpenedAt}
	if a.ResolvedAt != nil {
		o.ResolvedAt = a.ResolvedAt.Format(time.RFC3339)
	}
	return o
}

// scopeQuery is the query every observability read takes.
func scopeQuery(appID, rng string) url.Values {
	q := url.Values{}
	if appID != "" {
		q.Set("app", appID)
	}
	if rng != "" {
		q.Set("range", rng)
	}
	return q
}

// optionalApp resolves an environment and, when named, one of its apps.
func (c *call) optionalApp(ctx context.Context, project, environment, app string) (envRef, apiApps, string, error) {
	ref, _, err := c.environment(ctx, project, environment)
	if err != nil {
		return ref, apiApps{}, "", err
	}
	all, err := c.apps(ctx, ref)
	if err != nil {
		return ref, all, "", err
	}
	if app == "" {
		return ref, all, "", nil
	}
	a, err := findApp(all, ref, app)
	return ref, all, a.ID, err
}

func (c *call) storedLogs(ctx context.Context, ref envRef, q url.Values, names map[string]string) ([]LogLineOut, error) {
	var res struct {
		Lines []apiLogLine `json:"lines"`
	}
	if err := c.get(ctx, routeObsLogs, ref.params(), q, &res); err != nil {
		return nil, err
	}
	out := make([]LogLineOut, 0, len(res.Lines))
	// The API returns newest first; people read logs oldest first.
	for i := len(res.Lines) - 1; i >= 0; i-- {
		l := res.Lines[i]
		out = append(out, LogLineOut{Time: l.Time.Format(time.RFC3339Nano), App: names[l.AppID], Instance: l.Instance, Level: l.Severity, Text: l.Body, TraceID: l.TraceID})
	}
	return out, nil
}

func (c *call) liveLogs(ctx context.Context, a appRef, lines int) ([]LogLineOut, error) {
	var res struct {
		Lines []apiTailLine `json:"lines"`
	}
	if err := c.get(ctx, routeLogsTail, a.params(), url.Values{"lines": {strconv.Itoa(lines)}}, &res); err != nil {
		return nil, err
	}
	out := make([]LogLineOut, 0, len(res.Lines))
	for _, l := range res.Lines {
		out = append(out, LogLineOut{Time: l.Time, Instance: l.Instance, Text: l.Text})
	}
	return out, nil
}

func (c *call) obsStatus(ctx context.Context, ref envRef) (apiObsStatus, error) {
	var st apiObsStatus
	return st, c.get(ctx, routeObsStatus, ref.params(), nil, &st)
}

// looksLikeError picks error lines out of live logs, which carry no level.
func looksLikeError(text string) bool {
	t := strings.ToLower(text)
	for _, w := range []string{"error", "fatal", "panic", "exception", "traceback", "failed", "refused", "denied", "cannot", "can't"} {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}

func init() {
	define(&mcp.Tool{Name: "get_app_status", Title: "What's wrong with an app",
		Description: "Everything needed to tell why an app isn't working, in one call: its state and each instance's (crash loop, image can't be pulled, out of memory…), whether it runs the latest saved settings, the last deploy and the step it failed at with its details or build log, open alerts, and the latest error lines from its logs."},
		false, with(routeDeployments, routeDeploySteps, routeAlerts, routeObsStatus, routeObsLogs, routeLogsTail),
		func(ctx context.Context, c *call, in AppIn) (AppStatusOut, error) {
			a, err := c.resolveApp(ctx, in)
			if err != nil {
				return AppStatusOut{}, err
			}
			sum := summarize(a.app, a.all)
			out := AppStatusOut{App: a.app.Name, State: sum.State, Problem: sum.Problem, Stopped: a.app.StoppedAt != nil}
			if a.app.Status != nil {
				out.Instances = a.app.Status.Instances
			}
			switch {
			case a.app.DeployedRevision == nil:
				out.Deployed = "never deployed"
			case *a.app.DeployedRevision == a.app.LatestRevision:
				out.Deployed = fmt.Sprintf("revision %d, the latest", *a.app.DeployedRevision)
			default:
				out.Deployed = fmt.Sprintf("revision %d runs; saved changes up to revision %d aren't deployed", *a.app.DeployedRevision, a.app.LatestRevision)
			}
			if b, ok := a.all.Builds[a.app.ID]; ok {
				out.LatestBuild = &b
			}
			// The last deploy, and where it stopped.
			var hist apiDeployments
			if err := c.get(ctx, routeDeployments, a.params(), nil, &hist); err != nil {
				return AppStatusOut{}, err
			}
			if q, ok := latestDeploy(hist); ok {
				var steps apiSteps
				if err := c.get(ctx, routeDeploySteps, a.params(), q, &steps); err != nil {
					return AppStatusOut{}, err
				}
				d := &DeploySumOut{Status: steps.Status}
				for _, st := range steps.Steps {
					so := StepOut{Step: st.Label, State: st.State, Summary: st.Summary}
					if st.State == "failed" || st.State == "warning" {
						for _, l := range st.Lines {
							so.Details = append(so.Details, l.Text)
						}
						if st.Log != "" {
							so.Log = tail(st.Log, 4000)
						}
						if d.FailedStep == nil && st.State == "failed" {
							failed := so
							d.FailedStep = &failed
						}
					}
					d.Steps = append(d.Steps, StepOut{Step: so.Step, State: so.State, Summary: so.Summary})
				}
				out.LastDeploy = d
			}
			names := appNames(a.all)
			// Alerts and logs need app:observability, and the cluster's agent: report what
			// can't be read rather than fail the whole answer.
			var alerts struct {
				Alerts []apiAlertRow `json:"alerts"`
			}
			if err := c.get(ctx, routeAlerts, a.env.params(), nil, &alerts); err != nil {
				out.Notes = append(out.Notes, "alerts: "+err.Error())
			}
			for _, al := range alerts.Alerts {
				if al.AppID == a.app.ID && al.ResolvedAt == nil {
					out.OpenAlerts = append(out.OpenAlerts, alertOut(al, names))
				}
			}
			if a.app.DeployedRevision == nil || a.app.StoppedAt != nil {
				return out, nil // Nothing runs, so there are no logs to read
			}
			st, err := c.obsStatus(ctx, a.env)
			if err == nil && st.Enabled && st.Signals.Logs {
				q := scopeQuery(a.app.ID, "1h")
				q.Set("level", "error,fatal")
				q.Set("limit", "20")
				lines, err := c.storedLogs(ctx, a.env, q, names)
				if err != nil {
					out.Notes = append(out.Notes, "stored logs: "+err.Error())
				}
				out.RecentErrors = lines
				return out, nil
			}
			lines, err := c.liveLogs(ctx, a, 200)
			if err != nil {
				out.Notes = append(out.Notes, "live logs: "+err.Error())
				return out, nil
			}
			var errs []LogLineOut
			for _, l := range lines {
				if looksLikeError(l.Text) {
					errs = append(errs, l)
				}
			}
			if len(errs) == 0 {
				errs = lines // Without a level to go by, the latest lines are the best clue
				out.Notes = append(out.Notes, "no line looks like an error; these are the latest lines")
			}
			if len(errs) > 20 {
				errs = errs[len(errs)-20:]
			}
			out.RecentErrors = errs
			return out, nil
		})

	define(&mcp.Tool{Name: "get_logs", Title: "Read an app's latest logs",
		Description: "An app's latest log lines, oldest first. By default they come from the cluster's stored logs when it keeps them (they survive restarts and have levels), else straight from the running instances."},
		false, with(routeObsStatus, routeObsLogs, routeLogsTail), func(ctx context.Context, c *call, in LogsIn) (LogsOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return LogsOut{}, err
			}
			n := in.Lines
			if n <= 0 {
				n = 100
			}
			n = min(n, 500)
			source := in.Source
			if source == "" || source == "auto" {
				source = "live"
				if st, err := c.obsStatus(ctx, a.env); err == nil && st.Enabled && st.Signals.Logs {
					source = "stored"
				}
			}
			switch source {
			case "stored":
				q := scopeQuery(a.app.ID, "24h")
				q.Set("limit", strconv.Itoa(min(n, 200)))
				lines, err := c.storedLogs(ctx, a.env, q, appNames(a.all))
				return LogsOut{Source: "stored", Lines: lines}, err
			case "live":
				lines, err := c.liveLogs(ctx, a, n)
				out := LogsOut{Source: "live", Lines: lines}
				if err == nil && len(lines) == 0 {
					out.Note = "no lines arrived: the app may not be running or may write nothing"
				}
				return out, err
			}
			return LogsOut{}, errors.New("source must be auto, live or stored")
		})

	define(&mcp.Tool{Name: "search_logs", Title: "Search stored logs",
		Description: "Searches the logs the cluster keeps (its observability must be on), for one app or the whole environment: by text, level, JSON or logfmt field, or request (trace ID). Newest first."},
		false, with(routeObsLogs), func(ctx context.Context, c *call, in SearchLogsIn) (LogsOut, error) {
			ref, all, appID, err := c.optionalApp(ctx, in.Project, in.Environment, in.App)
			if err != nil {
				return LogsOut{}, err
			}
			q := scopeQuery(appID, in.Range)
			if in.Text != "" {
				q.Set("q", in.Text)
			}
			if len(in.Levels) > 0 {
				q.Set("level", strings.Join(in.Levels, ","))
			}
			for _, f := range in.Fields {
				q.Add("field", f)
			}
			if in.TraceID != "" {
				q.Set("trace", in.TraceID)
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 50
			}
			q.Set("limit", strconv.Itoa(min(limit, 200)))
			lines, err := c.storedLogs(ctx, ref, q, appNames(all))
			if err != nil {
				return LogsOut{}, err
			}
			// Searches read newest first; keep that order, it's what was asked.
			for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
				lines[i], lines[j] = lines[j], lines[i]
			}
			return LogsOut{Source: "stored", Lines: lines}, nil
		})

	define(&mcp.Tool{Name: "get_metrics", Title: "Request metrics",
		Description: "Requests, errors and duration percentiles (p50, p95, p99 in ms) for an environment or one app over a time range, in total and split by route, status or app. Needs the cluster's observability."},
		false, with(routeObsRed), func(ctx context.Context, c *call, in MetricsIn) (MetricsOut, error) {
			ref, all, appID, err := c.optionalApp(ctx, in.Project, in.Environment, in.App)
			if err != nil {
				return MetricsOut{}, err
			}
			q := scopeQuery(appID, in.Range)
			if in.By != "" {
				q.Set("by", in.By)
			}
			var res struct {
				Range  string    `json:"range"`
				From   time.Time `json:"from"`
				To     time.Time `json:"to"`
				By     string    `json:"by"`
				Groups []struct {
					apiRedStats
				} `json:"groups"`
				Total *struct {
					apiRedStats
					Points []struct {
						T time.Time `json:"t"`
						apiRedStats
					} `json:"points"`
				} `json:"total"`
			}
			if err := c.get(ctx, routeObsRed, ref.params(), q, &res); err != nil {
				return MetricsOut{}, err
			}
			names := appNames(all)
			out := MetricsOut{Range: res.Range, From: res.From.Format(time.RFC3339), To: res.To.Format(time.RFC3339), By: res.By, Groups: []RedOut{}}
			if res.Total == nil {
				out.Comment = "no requests in this range"
				return out, nil
			}
			t := redOut(res.Total.apiRedStats, names)
			t.Key = ""
			out.Total = &t
			for _, g := range res.Groups {
				out.Groups = append(out.Groups, redOut(g.apiRedStats, names))
			}
			worst, rate := "", 0.0
			for _, p := range res.Total.Points {
				if p.Requests > 0 && p.Errors > 0 {
					if r := float64(p.Errors) / float64(p.Requests); r > rate {
						worst, rate = fmt.Sprintf("%s: %d of %d requests failed", p.T.Format(time.RFC3339), p.Errors, p.Requests), r
					}
				}
			}
			out.Worst = worst
			return out, nil
		})

	define(&mcp.Tool{Name: "list_traces", Title: "List requests",
		Description: "Requests an environment's apps served (one per trace), newest first or in the sort asked for, with route, status and duration. Filter by text, failed only, or slowness; sort by slowest to find the slowest requests. Needs the cluster's observability with traces on."},
		false, with(routeObsTraces), func(ctx context.Context, c *call, in TracesIn) (TracesOut, error) {
			ref, all, appID, err := c.optionalApp(ctx, in.Project, in.Environment, in.App)
			if err != nil {
				return TracesOut{}, err
			}
			q := scopeQuery(appID, in.Range)
			if in.Text != "" {
				q.Set("q", in.Text)
			}
			if in.ErrorsOnly {
				q.Set("errors", "true")
			}
			if in.MinMs > 0 {
				q.Set("minMs", strconv.Itoa(in.MinMs))
			}
			if in.Sort != "" {
				q.Set("sort", in.Sort)
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 20
			}
			q.Set("limit", strconv.Itoa(min(limit, 50)))
			var res struct {
				Traces []struct {
					TraceID  string    `json:"traceId"`
					Time     time.Time `json:"time"`
					App      string    `json:"appId"`
					Name     string    `json:"name"`
					Method   string    `json:"method"`
					Route    string    `json:"route"`
					Status   string    `json:"status"`
					Error    bool      `json:"error"`
					Duration float64   `json:"durationMs"`
				} `json:"traces"`
				More bool `json:"more"`
			}
			if err := c.get(ctx, routeObsTraces, ref.params(), q, &res); err != nil {
				return TracesOut{}, err
			}
			names := appNames(all)
			out := TracesOut{Traces: []TraceSummaryOut{}, More: res.More}
			for _, t := range res.Traces {
				req := strings.TrimSpace(t.Method + " " + t.Route)
				if req == "" {
					req = t.Name
				}
				out.Traces = append(out.Traces, TraceSummaryOut{TraceID: t.TraceID, Time: t.Time.Format(time.RFC3339Nano), App: names[t.App],
					Request: req, Status: t.Status, Error: t.Error, DurationMs: t.Duration})
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "get_trace", Title: "Read one request",
		Description: "One request's spans in order, as a tree (depth), with timings, errors and attributes. Only this environment's spans are shown. Use search_logs with traceId for its log lines."},
		false, with(routeObsTrace), func(ctx context.Context, c *call, in TraceIn) (TraceOut, error) {
			ref, all, _, err := c.optionalApp(ctx, in.Project, in.Environment, "")
			if err != nil {
				return TraceOut{}, err
			}
			q := url.Values{}
			if in.At != "" {
				at, err := time.Parse(time.RFC3339Nano, in.At)
				if err != nil {
					return TraceOut{}, errors.New("at must be a time such as 2026-12-02T10:30:00Z")
				}
				q.Set("at", strconv.FormatInt(at.UnixNano(), 10))
			}
			params := ref.params()
			params["traceID"] = strings.ToLower(in.TraceID)
			var res struct {
				Spans []struct {
					SpanID     string            `json:"spanId"`
					ParentID   string            `json:"parentId"`
					App        string            `json:"appId"`
					Name       string            `json:"name"`
					Kind       string            `json:"kind"`
					StartNs    int64             `json:"startNs"`
					Duration   float64           `json:"durationMs"`
					Message    string            `json:"message"`
					Error      bool              `json:"error"`
					Attributes map[string]string `json:"attributes"`
				} `json:"spans"`
				Truncated bool `json:"truncated"`
			}
			if err := c.get(ctx, routeObsTrace, params, q, &res); err != nil {
				return TraceOut{}, err
			}
			if len(res.Spans) == 0 {
				return TraceOut{}, errors.New("no spans of this trace in this environment; give at if the request is older than an hour or two")
			}
			names := appNames(all)
			sort.Slice(res.Spans, func(i, j int) bool { return res.Spans[i].StartNs < res.Spans[j].StartNs })
			parent := map[string]string{}
			for _, sp := range res.Spans {
				parent[sp.SpanID] = sp.ParentID
			}
			depth := func(id string) int {
				d := 0
				for p := parent[id]; p != "" && d < 50; p = parent[p] {
					if _, ok := parent[p]; !ok {
						break
					}
					d++
				}
				return d
			}
			start := res.Spans[0].StartNs
			out := TraceOut{TraceID: in.TraceID, Truncated: res.Truncated}
			for _, sp := range res.Spans {
				attrs := sp.Attributes
				if len(attrs) > 20 {
					attrs = nil // Long attribute lists drown the tree; the web app shows them
				}
				out.Spans = append(out.Spans, SpanOut{Name: sp.Name, App: names[sp.App], Kind: sp.Kind, Depth: depth(sp.SpanID),
					StartMs: float64(sp.StartNs-start) / 1e6, DurationMs: sp.Duration, Error: sp.Error, Message: sp.Message, Attributes: attrs})
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "list_alerts", Title: "List alerts",
		Description: "An environment's open alerts (errors, slow requests, traffic stopped, and people's own rules) and those resolved in the last 7 days."},
		false, with(routeAlerts), func(ctx context.Context, c *call, in EnvironmentIn) (AlertsOut, error) {
			ref, all, _, err := c.optionalApp(ctx, in.Project, in.Environment, "")
			if err != nil {
				return AlertsOut{}, err
			}
			var res struct {
				Alerts []apiAlertRow `json:"alerts"`
				Status struct {
					Observed bool `json:"observed"`
				} `json:"status"`
			}
			if err := c.get(ctx, routeAlerts, ref.params(), nil, &res); err != nil {
				return AlertsOut{}, err
			}
			names := appNames(all)
			out := AlertsOut{Observed: res.Status.Observed, Alerts: []AlertOut{}}
			for _, a := range res.Alerts {
				out.Alerts = append(out.Alerts, alertOut(a, names))
			}
			sort.SliceStable(out.Alerts, func(i, j int) bool { return out.Alerts[i].Open && !out.Alerts[j].Open })
			return out, nil
		})

	destructive := false
	define(&mcp.Tool{Name: "acknowledge_alert", Title: "Acknowledge an alert",
		Description: "Marks an open alert as seen and closes it. If its rule still holds at the next check, a minute later, a new alert opens: only turning the rule off in the web app keeps it quiet.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive, IdempotentHint: true}},
		true, with(routeAcknowledge), func(ctx context.Context, c *call, in AlertIn) (ActionOut, error) {
			ref, _, _, err := c.optionalApp(ctx, in.Project, in.Environment, "")
			if err != nil {
				return ActionOut{}, err
			}
			params := ref.params()
			params["alertID"] = in.AlertID
			if err := c.do(ctx, routeAcknowledge, params, nil, map[string]any{}, nil); err != nil {
				return ActionOut{}, err
			}
			return ActionOut{Status: "acknowledged"}, nil
		})
}
