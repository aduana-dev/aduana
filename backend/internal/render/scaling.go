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

// Availability modes, from least to most protective. They only limit planned
// interruptions, such as a node being drained for an upgrade; crashes aren't affected.
const (
	// AvailabilityNone lets maintenance stop every instance at once.
	AvailabilityNone = "none"
	// AvailabilityOneAtATime lets maintenance stop one instance, then wait for its
	// replacement to be ready before stopping the next.
	AvailabilityOneAtATime = "one-at-a-time"
	// AvailabilityPercent keeps at least Value percent of the instances running.
	AvailabilityPercent = "percent"
	// AvailabilityCount keeps at least Value instances running.
	AvailabilityCount = "count"
)

// AvailabilitySpec is how much of the app planned maintenance may take down at once. It
// renders to a PodDisruptionBudget. An empty Mode is the default, which follows the
// number of instances until someone picks an option: see Effective.
type AvailabilitySpec struct {
	Mode  string `json:"mode,omitempty"`
	Value int32  `json:"value,omitempty"`
}

// Effective is the option that applies. By default an app with two or more instances
// is taken down one at a time; a single instance has nothing to keep running while it
// moves, so it isn't protected.
func (a AvailabilitySpec) Effective(i Instances) AvailabilitySpec {
	if a.Mode != "" {
		return a
	}
	if i.Min >= 2 {
		return AvailabilitySpec{Mode: AvailabilityOneAtATime}
	}
	return AvailabilitySpec{Mode: AvailabilityNone}
}

// Summary is how the change list shows availability.
func (a AvailabilitySpec) Summary(i Instances) string {
	if a.Mode == "" {
		return a.Effective(i).Summary(i) + " (default)"
	}
	switch a.Mode {
	case AvailabilityOneAtATime:
		return "One instance at a time"
	case AvailabilityPercent:
		return fmt.Sprintf("Keep at least %d%% running", a.Value)
	case AvailabilityCount:
		return fmt.Sprintf("Keep at least %d running", a.Value)
	}
	return "No protection"
}

func (a *AvailabilitySpec) normalize() {
	switch a.Mode {
	case AvailabilityPercent:
		if a.Value == 0 {
			a.Value = 50
		}
	case AvailabilityCount:
		if a.Value == 0 {
			a.Value = 1
		}
	case "", AvailabilityNone, AvailabilityOneAtATime:
		a.Value = 0
	} // Anything else is refused by validate
}

func (a AvailabilitySpec) validate(i Instances) error {
	switch a.Mode {
	case "", AvailabilityNone, AvailabilityOneAtATime:
		return nil
	case AvailabilityPercent:
		if a.Value < 10 || a.Value > 90 {
			return errors.New("the share of instances to keep running must be between 10% and 90%")
		}
		return nil
	case AvailabilityCount:
		// Keeping as many as the fewest that run would stop maintenance from ever moving one.
		if a.Value < 1 || a.Value >= i.Min {
			if i.Min == 1 {
				return errors.New("keeping a number of instances running needs at least 2 instances, so maintenance can still move one. Run more instances or choose another option")
			}
			return fmt.Errorf("with %d instances at the least, keep at most %d running, so maintenance can still move one", i.Min, i.Min-1)
		}
		return nil
	}
	return fmt.Errorf("%q isn't an availability option", a.Mode)
}

// budget is the PodDisruptionBudget spec, or nil when nothing is protected. A share to
// keep is written as a share that may be unavailable, which Kubernetes rounds up, so
// maintenance can always move at least one instance and is never blocked.
func (a AvailabilitySpec) budget(selector map[string]string) obj {
	spec := obj{
		"selector": obj{"matchLabels": selector},
		// An instance that is already failing never holds up maintenance.
		"unhealthyPodEvictionPolicy": "AlwaysAllow",
	}
	switch a.Mode {
	case AvailabilityOneAtATime:
		spec["maxUnavailable"] = 1
	case AvailabilityPercent:
		spec["maxUnavailable"] = fmt.Sprintf("%d%%", 100-a.Value)
	case AvailabilityCount:
		spec["minAvailable"] = a.Value
	default:
		return nil
	}
	return spec
}
