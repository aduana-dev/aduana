package render

import (
	"errors"
	"fmt"
)

func (i Instances) validate() error {
	if i.Min < 1 || i.Min > MaxInstances || i.Max > MaxInstances || i.Min > i.Max {
		return fmt.Errorf("instances must be between 1 and %d, with the minimum no higher than the maximum", MaxInstances)
	}
	if !i.Autoscale {
		return nil
	}
	if i.Max == i.Min {
		return errors.New("set a maximum above the minimum, or turn automatic scaling off to run a fixed number")
	}
	if i.TargetCPU == 0 && i.TargetMemory == 0 {
		return errors.New("choose CPU, memory, or both to scale by")
	}
	if i.TargetCPU != 0 && (i.TargetCPU < 10 || i.TargetCPU > 95) {
		return errors.New("the CPU level must be between 10% and 95%")
	}
	if i.TargetMemory != 0 && (i.TargetMemory < 10 || i.TargetMemory > 95) {
		return errors.New("the memory level must be between 10% and 95%")
	}
	if i.ScaleDownDelaySeconds < 0 || i.ScaleDownDelaySeconds > 3600 {
		return errors.New("the wait before removing instances must be between 0 and 3600 seconds")
	}
	return nil
}

// autoscaler is the HorizontalPodAutoscaler spec, or nil without automatic scaling.
func (i Instances) autoscaler(name string) obj {
	if !i.Autoscale {
		return nil
	}
	return obj{
		"scaleTargetRef": obj{"apiVersion": "apps/v1", "kind": "Deployment", "name": name},
		"minReplicas":    i.Min, "maxReplicas": i.Max,
		"metrics":  i.metrics(),
		"behavior": obj{"scaleDown": obj{"stabilizationWindowSeconds": i.ScaleDownDelaySeconds}},
	}
}

// metrics lists each resource to scale by. The autoscaler follows whichever asks for
// the most instances.
func (i Instances) metrics() []obj {
	var out []obj
	for _, m := range []struct {
		name   string
		target int32
	}{{"cpu", i.TargetCPU}, {"memory", i.TargetMemory}} {
		if m.target > 0 {
			out = append(out, obj{"type": "Resource", "resource": obj{
				"name": m.name, "target": obj{"type": "Utilization", "averageUtilization": m.target},
			}})
		}
	}
	return out
}

// budget is the PodDisruptionBudget spec, which limits planned interruptions such as a
// node being drained for an upgrade; crashes aren't affected. Two or more instances are
// stopped one at a time, each waiting for its replacement to be ready. A single instance
// has nothing to keep running while it moves, so it isn't protected and budget is nil.
func (i Instances) budget(selector map[string]string) obj {
	if i.Min < 2 {
		return nil
	}
	return obj{
		"selector":       obj{"matchLabels": selector},
		"maxUnavailable": 1,
		// An instance that is already failing never holds up maintenance.
		"unhealthyPodEvictionPolicy": "AlwaysAllow",
	}
}
