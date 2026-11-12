package render

import (
	"errors"
	"fmt"
	"strings"
)

// Health check types. An app with no type has no readiness check.
const (
	HealthHTTP = "http"
	HealthTCP  = "tcp"
	HealthExec = "exec"
)

// HealthSpec describes how to tell that an instance is ready for traffic. It becomes a
// Kubernetes readiness probe and nothing else: there are no startup or liveness probes,
// so a failing check removes an instance from rotation but never restarts it.
type HealthSpec struct {
	// Type is http, tcp, or exec. Empty means no check.
	Type string `json:"type,omitempty"`
	// Path is the URL path an http check requests.
	Path string `json:"path,omitempty"`
	// Port is the port an http or tcp check connects to. Zero is the app's main port.
	Port int32 `json:"port,omitempty"`
	// Command is what an exec check runs inside the container, in exec form. Exit
	// code 0 means ready.
	Command []string `json:"command,omitempty"`

	// InitialDelaySeconds is a pointer so that an explicit 0 can be told from unset.
	InitialDelaySeconds *int32 `json:"initialDelaySeconds,omitempty"`
	PeriodSeconds       int32  `json:"periodSeconds,omitempty"`
	TimeoutSeconds      int32  `json:"timeoutSeconds,omitempty"`
	FailureThreshold    int32  `json:"failureThreshold,omitempty"`
}

func (h *HealthSpec) normalize() {
	h.Type = strings.ToLower(strings.TrimSpace(h.Type))
	if h.Type == "" {
		*h = HealthSpec{}
		return
	}
	h.Path = strings.TrimSpace(h.Path)
	if h.Type != HealthHTTP {
		h.Path = ""
	}
	if h.Type == HealthExec {
		h.Port = 0
	} else {
		h.Command = nil
	}
	if h.InitialDelaySeconds == nil {
		d := int32(30)
		h.InitialDelaySeconds = &d
	}
	if h.PeriodSeconds == 0 {
		h.PeriodSeconds = 60
	}
	if h.TimeoutSeconds == 0 {
		h.TimeoutSeconds = 1
	}
	if h.FailureThreshold == 0 {
		h.FailureThreshold = 2
	}
}

func (h HealthSpec) validate() error {
	switch h.Type {
	case "":
		return nil
	case HealthHTTP:
		if !strings.HasPrefix(h.Path, "/") {
			return errors.New("the health check must be a path such as /healthz")
		}
	case HealthTCP:
	case HealthExec:
		if len(h.Command) == 0 || strings.TrimSpace(h.Command[0]) == "" {
			return errors.New("the health check command must begin with a program")
		}
		size := 0
		for _, part := range h.Command {
			size += len(part)
		}
		if len(h.Command) > 64 || size > 4096 {
			return errors.New("the health check command is too long")
		}
	default:
		return errors.New("the health check must be http, tcp, or exec")
	}
	if h.Port < 0 || h.Port > 65535 {
		return errors.New("the health check port must be between 1 and 65535")
	}
	if d := h.InitialDelaySeconds; d != nil && (*d < 0 || *d > 600) {
		return errors.New("the health check initial delay must be between 0 and 600 seconds")
	}
	if h.PeriodSeconds < 1 || h.PeriodSeconds > 300 {
		return errors.New("the health check interval must be between 1 and 300 seconds")
	}
	if h.TimeoutSeconds < 1 || h.TimeoutSeconds > 60 {
		return errors.New("the health check timeout must be between 1 and 60 seconds")
	}
	if h.FailureThreshold < 1 || h.FailureThreshold > 20 {
		return fmt.Errorf("the health check failure threshold must be between 1 and 20")
	}
	return nil
}

// readinessProbe is the Kubernetes probe for the check, or nil when there is none.
func (h HealthSpec) readinessProbe() obj {
	var port any = "http"
	if h.Port != 0 {
		port = h.Port
	}
	probe := obj{
		"periodSeconds": h.PeriodSeconds, "timeoutSeconds": h.TimeoutSeconds,
		"failureThreshold": h.FailureThreshold, "successThreshold": 1,
	}
	if h.InitialDelaySeconds != nil && *h.InitialDelaySeconds > 0 {
		probe["initialDelaySeconds"] = *h.InitialDelaySeconds
	}
	switch h.Type {
	case HealthHTTP:
		probe["httpGet"] = obj{"path": h.Path, "port": port}
	case HealthTCP:
		probe["tcpSocket"] = obj{"port": port}
	case HealthExec:
		probe["exec"] = obj{"command": h.Command}
	default:
		return nil
	}
	return probe
}

// Summary is how the check reads in a list of changes. It includes the port and timings,
// since a change to any of them is a change to the check.
func (h HealthSpec) Summary() string {
	var what string
	switch h.Type {
	case HealthHTTP:
		what = "http " + h.Path
	case HealthTCP:
		what = "tcp"
	case HealthExec:
		what = "exec " + strings.Join(h.Command, " ")
	default:
		return ""
	}
	if h.Port != 0 {
		what += fmt.Sprintf(" on port %d", h.Port)
	}
	delay := int32(0)
	if h.InitialDelaySeconds != nil {
		delay = *h.InitialDelaySeconds
	}
	return fmt.Sprintf("%s (delay %ds, every %ds, timeout %ds, %d failures)", what, delay, h.PeriodSeconds, h.TimeoutSeconds, h.FailureThreshold)
}
