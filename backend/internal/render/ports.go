package render

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// AppPort is an extra port an app listens on, besides its main application port. Other apps reach
// it on the same number through the app's Service. Public routes and the health check
// always use the main port.
type AppPort struct {
	Name     string `json:"name"`
	Port     int32  `json:"port"`
	Protocol string `json:"protocol"` // TCP or UDP
}

// A Kubernetes port name: up to 15 characters, lowercase letters, numbers, and dashes.
var portNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,13}[a-z0-9])?$`)

func normalizePorts(ports []AppPort) []AppPort {
	out := make([]AppPort, len(ports))
	for i, p := range ports {
		p.Name = strings.ToLower(strings.TrimSpace(p.Name))
		p.Protocol = strings.ToUpper(strings.TrimSpace(p.Protocol))
		if p.Protocol == "" {
			p.Protocol = "TCP"
		}
		out[i] = p
	}
	return out
}

func validatePorts(main int32, ports []AppPort) error {
	if len(ports) > 20 {
		return errors.New("an app can have at most 20 extra ports")
	}
	names := map[string]bool{"http": true}
	numbers := map[string]bool{fmt.Sprintf("%d/TCP", main): true}
	for _, p := range ports {
		if !portNamePattern.MatchString(p.Name) || !strings.ContainsAny(p.Name, "abcdefghijklmnopqrstuvwxyz") {
			return fmt.Errorf("%q isn't a valid port name. Use up to 15 lowercase letters, numbers, and dashes, such as grpc", p.Name)
		}
		if names[p.Name] {
			if p.Name == "http" {
				return errors.New(`"http" is the main port's name. Choose another name`)
			}
			return fmt.Errorf("the port name %s is used twice", p.Name)
		}
		names[p.Name] = true
		if p.Port < 1 || p.Port > 65535 {
			return fmt.Errorf("port %s must be between 1 and 65535", p.Name)
		}
		if p.Protocol != "TCP" && p.Protocol != "UDP" {
			return fmt.Errorf("port %s must use TCP or UDP", p.Name)
		}
		key := fmt.Sprintf("%d/%s", p.Port, p.Protocol)
		if numbers[key] {
			return fmt.Errorf("port %d/%s is listed twice", p.Port, p.Protocol)
		}
		numbers[key] = true
	}
	return nil
}

func (s AppSpec) hasTCPPort(name string) bool {
	_, ok := s.routePort(name)
	return ok
}

// routePort finds the extra TCP port a route points to.
func (s AppSpec) routePort(name string) (AppPort, bool) {
	for _, p := range s.Ports {
		if p.Name == name && p.Protocol == "TCP" {
			return p, true
		}
	}
	return AppPort{}, false
}

// servicePortFor is the Service port a route's backend uses.
func (s AppSpec) servicePortFor(r Route) int32 {
	if p, ok := s.routePort(r.Port); ok {
		return p.Port
	}
	return s.Port
}

// publicPorts are the pod ports that routes reach, for the public network policy.
func (s AppSpec) publicPorts(routes []Route) []obj {
	out := []obj{{"port": s.Port}}
	seen := map[string]bool{}
	for _, r := range routes {
		if p, ok := s.routePort(r.Port); ok && !seen[p.Name] {
			seen[p.Name] = true
			out = append(out, obj{"port": p.Port})
		}
	}
	return out
}
