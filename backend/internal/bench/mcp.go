package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"strings"
	"time"
)

// runMCP is one person's Claude Code connection. /mcp is stateless and answers in JSON, so
// each tool call is one POST with the bearer token, exactly what the client sends.
func (l *Load) runMCP(ctx context.Context, p *Person, v view) {
	c := &caller{base: l.Base, hc: l.HTTP, bearer: p.MCPToken, ip: p.IP}
	env := map[string]any{"project": v.project.Name, "environment": v.env.Name}
	app := map[string]any{"project": v.project.Name, "environment": v.env.Name, "app": v.app.Name}
	if !sleep(ctx, time.Duration(mrand.Int64N(int64(mcpBurstEvery)))) {
		return
	}
	for burst := 1; ; burst++ {
		// One burst in five also changes something.
		calls := []struct {
			tool string
			args map[string]any
		}{{"list_projects", map[string]any{}}, {"list_apps", env}, {"get_app", app}, {"get_app_status", app}, {"list_pending_changes", env}}
		if mrand.IntN(mcpWriteEvery) == 0 {
			set := map[string]any{"project": v.project.Name, "environment": v.env.Name, "app": v.app.Name,
				"set": []map[string]any{{"name": "BENCH_FROM_CLAUDE", "value": fmt.Sprintf("%d-%d", p.Index, burst)}}}
			calls = append(calls, struct {
				tool string
				args map[string]any
			}{"set_variables", set})
		}
		began := time.Now()
		for i, call := range calls {
			started := time.Now()
			err := c.tool(ctx, i+1, call.tool, call.args)
			if ctx.Err() != nil {
				return
			}
			l.Rec.Observe("MCP "+call.tool, call.tool == "set_variables", time.Since(started), err)
			if !sleep(ctx, mcpCallGap) {
				return
			}
		}
		if !sleep(ctx, mcpBurstEvery-time.Since(began)) {
			return
		}
	}
}

// tool calls one MCP tool. A tool that answers with isError failed, whatever the HTTP status.
func (c *caller) tool(ctx context.Context, id int, name string, args map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second) // get_deploy_status may wait 45 s by design
	defer cancel()
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/mcp", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.bearer)
	req.Header.Set("X-Forwarded-For", c.ip)
	res, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return &apiError{Status: res.StatusCode, Body: string(body)}
	}
	// The answer is JSON, or one server-sent event holding it.
	if i := bytes.Index(body, []byte("data: ")); i >= 0 && !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		body = body[i+len("data: "):]
		if j := bytes.IndexByte(body, '\n'); j >= 0 {
			body = body[:j]
		}
	}
	var out struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("reading the answer: %w: %s", err, truncate(string(body), 120))
	}
	if out.Error != nil {
		return errors.New(out.Error.Message)
	}
	if out.Result.IsError {
		var text []string
		for _, c := range out.Result.Content {
			text = append(text, c.Text)
		}
		return errors.New("tool error: " + strings.Join(text, " "))
	}
	return nil
}
