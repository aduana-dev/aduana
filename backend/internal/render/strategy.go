package render

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Deployment strategies: how a new revision replaces the running one.
const (
	// StrategyRolling replaces instances a few at a time, so the app keeps serving.
	StrategyRolling = "rolling"
	// StrategyRecreate stops every instance before starting the new ones. The app is down
	// in between, but two versions never run at once.
	StrategyRecreate = "recreate"
	// StrategyBlueGreen starts the new revision beside the live one and moves all traffic
	// at once when it is promoted.
	StrategyBlueGreen = "blueGreen"
)

// Workload types: what the app runs as.
const (
	// WorkloadStateless runs interchangeable instances as a Deployment.
	WorkloadStateless = "stateless"
	// WorkloadStateful runs instances with stable names and addresses as a StatefulSet,
	// started and updated in order.
	WorkloadStateful = "stateful"
)

// Start orders: how a stateful app's instances start, stop and scale.
const (
	// StartOrdered starts each instance once the one before it is ready, and stops them
	// in reverse. It's the default.
	StartOrdered = "ordered"
	// StartParallel starts and stops every instance at once, as clustered apps such as
	// RabbitMQ need after a full restart. Updates still replace one instance at a time.
	StartParallel = "parallel"
)

// Preview modes: how the candidate of a blue/green rollout is reached before promotion.
const (
	PreviewNone      = "none"
	PreviewHeader    = "header"
	PreviewSubdomain = "subdomain"
)

const (
	DefaultSurge             = "25%"
	DefaultUnavailable       = "25%"
	DefaultBlueGreenDelay    = 300
	DefaultPreviewHeader     = "X-Aduana-Preview"
	DefaultPreviewValue      = "true"
	DefaultPreviewSuffix     = "preview"
	maxBlueGreenDelaySeconds = 3600
)

// DeploySpec is the app's deployment strategy. Only the part for the chosen strategy is
// kept: normalize clears the others.
type DeploySpec struct {
	// Workload is stateful, or empty for stateless, so specs from before it stay
	// unchanged. A stateful app always updates rolling, one instance at a time.
	Workload string `json:"workload,omitempty"`
	// StartOrder is how a stateful app's instances start: empty (ordered) or parallel.
	StartOrder string        `json:"startOrder,omitempty"`
	Strategy   string        `json:"strategy"`
	Rolling    RollingSpec   `json:"rolling"`
	BlueGreen  BlueGreenSpec `json:"blueGreen"`
}

// RollingSpec limits how far a rolling update may go above, and below, the number of
// instances. Each is a count such as "1" or a share such as "25%".
type RollingSpec struct {
	MaxSurge       string `json:"maxSurge,omitempty"`
	MaxUnavailable string `json:"maxUnavailable,omitempty"`
}

// BlueGreenSpec is how a blue/green rollout behaves.
type BlueGreenSpec struct {
	// AutoPromote moves traffic as soon as the new revision is healthy. Otherwise
	// someone promotes it.
	AutoPromote bool `json:"autoPromote,omitempty"`
	// ScaleDownDelaySeconds keeps the previous revision running after promotion, so
	// rolling back is only a switch of traffic.
	ScaleDownDelaySeconds int32       `json:"scaleDownDelaySeconds"`
	Preview               PreviewSpec `json:"preview"`
}

// PreviewSpec is how people reach the candidate before it is promoted.
type PreviewSpec struct {
	Mode string `json:"mode,omitempty"`
	// Header mode: requests to the app's routes carrying this header and value.
	HeaderName  string `json:"headerName,omitempty"`
	HeaderValue string `json:"headerValue,omitempty"`
	// Subdomain mode: a.example.com is previewed at a-<Suffix>.example.com.
	Suffix string `json:"suffix,omitempty"`
}

// BlueGreen reports whether the app is deployed blue/green.
func (d DeploySpec) IsBlueGreen() bool { return d.Strategy == StrategyBlueGreen }

// IsStateful reports whether the app runs as a StatefulSet.
func (d DeploySpec) IsStateful() bool { return d.Workload == WorkloadStateful }

// Summary is how the change list shows the strategy.
func (d DeploySpec) Summary() string {
	if d.IsStateful() {
		if d.StartOrder == StartParallel {
			return "Stateful · instances start together, update one at a time"
		}
		return "Stateful · rolling, one instance at a time"
	}
	switch d.Strategy {
	case StrategyRecreate:
		return "Recreate"
	case StrategyBlueGreen:
		parts := []string{"Blue/Green"}
		if d.BlueGreen.AutoPromote {
			parts = append(parts, "automatic promotion")
		} else {
			parts = append(parts, "manual promotion")
		}
		parts = append(parts, "previous kept "+waitLabel(d.BlueGreen.ScaleDownDelaySeconds))
		switch d.BlueGreen.Preview.Mode {
		case PreviewHeader:
			parts = append(parts, "preview with "+d.BlueGreen.Preview.HeaderName+": "+d.BlueGreen.Preview.HeaderValue)
		case PreviewSubdomain:
			parts = append(parts, "preview at *-"+d.BlueGreen.Preview.Suffix)
		}
		return strings.Join(parts, " · ")
	}
	return fmt.Sprintf("Rolling (up to %s extra, %s unavailable)", d.Rolling.MaxSurge, d.Rolling.MaxUnavailable)
}

func (d *DeploySpec) normalize() {
	if d.Workload == WorkloadStateless {
		d.Workload = "" // The default is kept empty
	}
	if d.StartOrder == StartOrdered || !d.IsStateful() {
		d.StartOrder = "" // The default is kept empty
	}
	if d.IsStateful() {
		// A StatefulSet updates one instance at a time and has no surge or blue/green.
		d.Strategy, d.Rolling, d.BlueGreen = StrategyRolling, RollingSpec{}, BlueGreenSpec{}
		return
	}
	if d.Strategy == "" {
		d.Strategy = StrategyRolling
	}
	if d.Strategy == StrategyRolling {
		d.Rolling.MaxSurge = strings.TrimSpace(d.Rolling.MaxSurge)
		d.Rolling.MaxUnavailable = strings.TrimSpace(d.Rolling.MaxUnavailable)
		if d.Rolling.MaxSurge == "" {
			d.Rolling.MaxSurge = DefaultSurge
		}
		if d.Rolling.MaxUnavailable == "" {
			d.Rolling.MaxUnavailable = DefaultUnavailable
		}
	} else {
		d.Rolling = RollingSpec{}
	}
	if d.Strategy != StrategyBlueGreen {
		d.BlueGreen = BlueGreenSpec{}
		return
	}
	bg := &d.BlueGreen
	p := &bg.Preview
	if p.Mode == "" {
		p.Mode = PreviewNone
	}
	switch p.Mode {
	case PreviewHeader:
		p.HeaderName = strings.TrimSpace(p.HeaderName)
		if p.HeaderName == "" {
			p.HeaderName = DefaultPreviewHeader
		}
		if p.HeaderValue == "" {
			p.HeaderValue = DefaultPreviewValue
		}
		p.Suffix = ""
	case PreviewSubdomain:
		p.Suffix = strings.ToLower(strings.TrimSpace(p.Suffix))
		if p.Suffix == "" {
			p.Suffix = DefaultPreviewSuffix
		}
		p.HeaderName, p.HeaderValue = "", ""
	case PreviewNone:
		*p = PreviewSpec{Mode: PreviewNone}
	}
}

var (
	amountPattern = regexp.MustCompile(`^(\d{1,3})%$|^(\d{1,4})$`)
	// headerPattern is an HTTP field name: a token.
	headerPattern = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")
)

// amount reads a rolling update limit: a count, or a share from 0% to 100%.
func amount(v string) (int, bool, error) {
	m := amountPattern.FindStringSubmatch(v)
	if m == nil {
		return 0, false, fmt.Errorf("%q isn't a number of instances or a share such as 25%%", v)
	}
	if m[1] != "" {
		n, _ := strconv.Atoi(m[1])
		if n > 100 {
			return 0, false, errors.New("a share can be at most 100%")
		}
		return n, true, nil
	}
	n, _ := strconv.Atoi(m[2])
	return n, false, nil
}

func (d DeploySpec) validate(s *AppSpec) error {
	switch d.Workload {
	case "", WorkloadStateless: // Empty is a spec that wasn't normalized: the default
	case WorkloadStateful:
		if d.Strategy != "" && d.Strategy != StrategyRolling {
			return errors.New("a stateful app updates one instance at a time; choose Rolling")
		}
		if d.StartOrder != "" && d.StartOrder != StartOrdered && d.StartOrder != StartParallel {
			return fmt.Errorf("%q isn't a start order", d.StartOrder)
		}
		return nil
	default:
		return fmt.Errorf("%q isn't a workload type", d.Workload)
	}
	switch d.Strategy {
	case "", StrategyRecreate: // Empty is a spec that wasn't normalized: the default
		return nil
	case StrategyRolling:
		surge, _, err := amount(d.Rolling.MaxSurge)
		if err != nil {
			return fmt.Errorf("extra instances: %w", err)
		}
		unavailable, _, err := amount(d.Rolling.MaxUnavailable)
		if err != nil {
			return fmt.Errorf("unavailable instances: %w", err)
		}
		if surge == 0 && unavailable == 0 {
			return errors.New("allow at least one extra or one unavailable instance, or the update can never start")
		}
		return nil
	case StrategyBlueGreen:
		bg := d.BlueGreen
		if bg.ScaleDownDelaySeconds < 0 || bg.ScaleDownDelaySeconds > maxBlueGreenDelaySeconds {
			return fmt.Errorf("the time to keep the previous revision must be between 0 and %d seconds", maxBlueGreenDelaySeconds)
		}
		p := bg.Preview
		switch p.Mode {
		case PreviewNone:
			return nil
		case PreviewHeader:
			if !s.Networking() {
				return errors.New("a preview header needs networking on")
			}
			if len(p.HeaderName) > 64 || !headerPattern.MatchString(p.HeaderName) || strings.EqualFold(p.HeaderName, "host") {
				return fmt.Errorf("%q can't be used as the preview header", p.HeaderName)
			}
			if len(p.HeaderValue) > 128 || strings.ContainsAny(p.HeaderValue, "\r\n\x00") {
				return errors.New("the preview header value must be one line of at most 128 characters")
			}
			// Each path gets a twin rule matching the header; a route holds at most 16 rules.
			paths := map[string]int{}
			for _, r := range s.Routes {
				paths[r.Host]++
				if paths[r.Host] > 8 {
					return fmt.Errorf("previewing by header allows at most 8 paths on %s", r.Host)
				}
			}
			return nil
		case PreviewSubdomain:
			if !s.Networking() {
				return errors.New("a preview subdomain needs networking on")
			}
			if len(p.Suffix) > 20 || !labelPattern.MatchString(p.Suffix) {
				return errors.New("the preview suffix must be up to 20 lowercase letters, numbers, and dashes")
			}
			for _, r := range s.Routes {
				if h := PreviewHost(r.Host, p.Suffix); len(strings.SplitN(h, ".", 2)[0]) > 63 {
					return fmt.Errorf("the preview name for %s would be longer than 63 characters", r.Host)
				}
			}
			return nil
		}
		return fmt.Errorf("%q isn't a preview option", p.Mode)
	}
	return fmt.Errorf("%q isn't a deployment strategy", d.Strategy)
}

// PreviewHost is host with the suffix added to its first label: a.example.com becomes
// a-preview.example.com, which the base domain's wildcard listener and certificate cover.
func PreviewHost(host, suffix string) string {
	label, rest, _ := strings.Cut(host, ".")
	return label + "-" + suffix + "." + rest
}

// PreviewHosts are the hosts that reach the candidate in subdomain mode.
func (s AppSpec) PreviewHosts() []string {
	if !s.Deploy.IsBlueGreen() || s.Deploy.BlueGreen.Preview.Mode != PreviewSubdomain || !s.Networking() {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range s.Routes {
		h := PreviewHost(r.Host, s.Deploy.BlueGreen.Preview.Suffix)
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

// intOrString is how Kubernetes reads a count-or-share field.
func intOrString(v string) any {
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	return v
}

// strategy is the Deployment's strategy. A blue/green slot never changes while it serves,
// except on a restart, so it rolls with the defaults.
func (d DeploySpec) strategy() obj {
	if d.Strategy == StrategyRecreate {
		return obj{"type": "Recreate"}
	}
	surge, unavailable := DefaultSurge, DefaultUnavailable
	if d.Strategy == StrategyRolling {
		if d.Rolling.MaxSurge != "" {
			surge = d.Rolling.MaxSurge
		}
		if d.Rolling.MaxUnavailable != "" {
			unavailable = d.Rolling.MaxUnavailable
		}
	}
	return obj{"type": "RollingUpdate", "rollingUpdate": obj{
		"maxSurge": intOrString(surge), "maxUnavailable": intOrString(unavailable),
	}}
}

// updateStrategy is the StatefulSet's: one instance at a time, highest ordinal first,
// each waiting for the one before to be ready.
// podManagementPolicy is how the StatefulSet starts and stops instances.
func (d DeploySpec) podManagementPolicy() string {
	if d.StartOrder == StartParallel {
		return "Parallel"
	}
	return "OrderedReady"
}

func (d DeploySpec) updateStrategy() obj {
	return obj{"type": "RollingUpdate"}
}

// ClaimedRoutes are the host and path pairs the app holds on the cluster: its routes,
// and in subdomain preview mode the same paths on each preview host.
func (s AppSpec) ClaimedRoutes() []Route {
	out := append([]Route{}, s.Routes...)
	if !s.Deploy.IsBlueGreen() || s.Deploy.BlueGreen.Preview.Mode != PreviewSubdomain || !s.Networking() {
		return out
	}
	for _, r := range s.Routes {
		out = append(out, Route{Host: PreviewHost(r.Host, s.Deploy.BlueGreen.Preview.Suffix), Path: r.Path})
	}
	return out
}
