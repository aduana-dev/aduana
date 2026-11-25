package render

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStrategyDefaultsToTheKubernetesRollingUpdate(t *testing.T) {
	// Old revisions have no deploy settings: they render what Kubernetes did by default,
	// so upgrading never rolls a running app.
	var spec AppSpec
	if err := json.Unmarshal([]byte(`{"image":"nginx:1","port":8080}`), &spec); err != nil {
		t.Fatal(err)
	}
	spec.Normalize()
	if spec.Deploy.Strategy != StrategyRolling || spec.Deploy.Rolling.MaxSurge != "25%" || spec.Deploy.Rolling.MaxUnavailable != "25%" {
		t.Fatalf("defaults: %+v", spec.Deploy)
	}
	p, err := EnvironmentBundle(env, []App{app()}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	got := mustJSON(t, decodeAll(t, p.Manifests)["Deployment/checkout"]["spec"].(map[string]any)["strategy"])
	if got != `{"rollingUpdate":{"maxSurge":"25%","maxUnavailable":"25%"},"type":"RollingUpdate"}` {
		t.Fatalf("strategy: %s", got)
	}
}

func TestStrategies(t *testing.T) {
	for _, c := range []struct {
		deploy DeploySpec
		want   string
	}{
		{DeploySpec{Strategy: StrategyRolling, Rolling: RollingSpec{MaxSurge: "1", MaxUnavailable: "0"}},
			`{"rollingUpdate":{"maxSurge":1,"maxUnavailable":0},"type":"RollingUpdate"}`},
		{DeploySpec{Strategy: StrategyRecreate, Rolling: RollingSpec{MaxSurge: "1"}}, `{"type":"Recreate"}`},
	} {
		a := app(func(a *App) {
			a.Spec.Deploy = c.deploy
			a.Spec.Normalize()
		})
		if err := a.Spec.Validate(nil); err != nil {
			t.Fatal(err)
		}
		p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
		if err != nil {
			t.Fatal(err)
		}
		if got := mustJSON(t, decodeAll(t, p.Manifests)["Deployment/checkout"]["spec"].(map[string]any)["strategy"]); got != c.want {
			t.Errorf("%+v: got %s, want %s", c.deploy, got, c.want)
		}
	}
}

func TestStrategyValidation(t *testing.T) {
	route := []Route{{Host: "checkout.apps.example.com", Path: "/"}}
	for _, c := range []struct {
		name   string
		deploy DeploySpec
		routes []Route
		port   int32
		want   string // "" when valid
	}{
		{"surge share", DeploySpec{Strategy: StrategyRolling, Rolling: RollingSpec{MaxSurge: "50%", MaxUnavailable: "0"}}, nil, 8080, ""},
		{"both zero", DeploySpec{Strategy: StrategyRolling, Rolling: RollingSpec{MaxSurge: "0", MaxUnavailable: "0%"}}, nil, 8080, "at least one"},
		{"over 100%", DeploySpec{Strategy: StrategyRolling, Rolling: RollingSpec{MaxSurge: "150%"}}, nil, 8080, "at most 100%"},
		{"not a number", DeploySpec{Strategy: StrategyRolling, Rolling: RollingSpec{MaxSurge: "lots"}}, nil, 8080, "isn't a number"},
		{"unknown", DeploySpec{Strategy: "canary"}, nil, 8080, "isn't a deployment strategy"},
		{"blue/green", DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{ScaleDownDelaySeconds: 300}}, route, 8080, ""},
		{"delay too long", DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{ScaleDownDelaySeconds: 7200}}, route, 8080, "between 0 and 3600"},
		{"header", DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{Preview: PreviewSpec{Mode: PreviewHeader}}}, route, 8080, ""},
		{"host header", DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{Preview: PreviewSpec{Mode: PreviewHeader, HeaderName: "Host"}}}, route, 8080, "can't be used"},
		{"bad header", DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{Preview: PreviewSpec{Mode: PreviewHeader, HeaderName: "x preview"}}}, route, 8080, "can't be used"},
		{"subdomain", DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{Preview: PreviewSpec{Mode: PreviewSubdomain, Suffix: "next"}}}, route, 8080, ""},
		{"bad suffix", DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{Preview: PreviewSpec{Mode: PreviewSubdomain, Suffix: "Next_1"}}}, route, 8080, "suffix"},
		{"preview without networking", DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{Preview: PreviewSpec{Mode: PreviewSubdomain}}}, nil, 0, "networking"},
	} {
		s := AppSpec{Image: "nginx:1", Port: c.port, Routes: c.routes, Deploy: c.deploy}
		s.Normalize()
		err := s.Validate([]string{"apps.example.com"})
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
}

func TestHeaderPreviewNeedsRoomForTwinRules(t *testing.T) {
	s := AppSpec{Image: "nginx:1", Port: 8080, Deploy: DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{Preview: PreviewSpec{Mode: PreviewHeader}}}}
	for i := range 9 {
		s.Routes = append(s.Routes, Route{Host: "checkout.apps.example.com", Path: "/p" + string(rune('a'+i))})
	}
	s.Normalize()
	if err := s.Validate([]string{"apps.example.com"}); err == nil || !strings.Contains(err.Error(), "at most 8 paths") {
		t.Fatalf("got %v", err)
	}
}

func blueGreen(preview PreviewSpec) func(*App) {
	return func(a *App) {
		a.Spec.Routes = []Route{{Host: "checkout.apps.example.com", Path: "/"}, {Host: "checkout.apps.example.com", Path: "/api", StripPrefix: true}}
		a.Spec.Variables = map[string]string{"MODE": "live"}
		a.Spec.Deploy = DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{ScaleDownDelaySeconds: 300, Preview: preview}}
		a.Spec.Instances = Instances{Min: 2, Max: 2}
		a.Spec.Normalize()
	}
}

// slots lays out a blue/green app as a rollout in progress: blue serves live, green runs
// the candidate.
func slots(a *App, candidate func(*AppSpec)) {
	live := Workload{Slot: SlotBlue, Spec: a.Spec, Image: a.Image, Secrets: a.Secrets}
	next := live
	next.Slot = SlotGreen
	next.Image = "ghcr.io/acme/checkout:2"
	next.Spec.Variables = map[string]string{"MODE": "candidate"}
	if candidate != nil {
		candidate(&next.Spec)
		next.Spec.Normalize()
	}
	a.Workloads, a.ServeSlot, a.PreviewSlot = []Workload{live, next}, SlotBlue, SlotGreen
}

func TestBlueGreenSlots(t *testing.T) {
	a := app(blueGreen(PreviewSpec{Mode: PreviewNone}))
	slots(&a, nil)
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	if _, ok := objs["Deployment/checkout"]; ok {
		t.Fatal("a slotted app still renders the Deployment named after it")
	}
	for slot, image := range map[string]string{"blue": "ghcr.io/acme/checkout:1", "green": "ghcr.io/acme/checkout:2"} {
		d := objs["Deployment/checkout-"+slot]
		spec := d["spec"].(map[string]any)
		if got := mustJSON(t, spec["selector"]); got != `{"matchLabels":{"aduana.io/app":"checkout","aduana.io/slot":"`+slot+`"}}` {
			t.Errorf("%s selector: %s", slot, got)
		}
		c := spec["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		if c["image"] != image {
			t.Errorf("%s image: %v", slot, c["image"])
		}
		// Each slot reads its own revision's values.
		if got := mustJSON(t, c["envFrom"]); got != `[{"configMapRef":{"name":"checkout-`+slot+`"}}]` {
			t.Errorf("%s envFrom: %s", slot, got)
		}
	}
	if objs["ConfigMap/checkout-blue"]["data"].(map[string]any)["MODE"] != "live" || objs["ConfigMap/checkout-green"]["data"].(map[string]any)["MODE"] != "candidate" {
		t.Error("slot ConfigMaps don't hold their own revision's values")
	}
	// The app's own ConfigMap, which other apps reference, holds what serves.
	if objs["ConfigMap/checkout"]["data"].(map[string]any)["MODE"] != "live" {
		t.Error("the app's ConfigMap doesn't follow the live revision")
	}
	if got := mustJSON(t, objs["Service/checkout"]["spec"].(map[string]any)["selector"]); got != `{"aduana.io/app":"checkout","aduana.io/slot":"blue"}` {
		t.Errorf("service selector: %s", got)
	}
	if got := mustJSON(t, objs["Service/checkout-preview"]["spec"].(map[string]any)["selector"]); got != `{"aduana.io/app":"checkout","aduana.io/slot":"green"}` {
		t.Errorf("preview selector: %s", got)
	}
	if got := mustJSON(t, objs["PodDisruptionBudget/checkout"]["spec"].(map[string]any)["selector"]); !strings.Contains(got, `"aduana.io/slot":"blue"`) {
		t.Errorf("budget selector: %s", got)
	}
	// Network policies cover both slots.
	if got := mustJSON(t, objs["NetworkPolicy/checkout-public"]["spec"].(map[string]any)["podSelector"]); got != `{"matchLabels":{"aduana.io/app":"checkout"}}` {
		t.Errorf("public policy selector: %s", got)
	}
	// Without a preview mode, nothing public reaches the candidate.
	for key, o := range objs {
		if strings.HasPrefix(key, "HTTPRoute/") && strings.Contains(mustJSON(t, o), "checkout-preview") {
			t.Errorf("%s reaches the candidate", key)
		}
	}
}

func TestBlueGreenScaledDownSlotAndAutoscaler(t *testing.T) {
	a := app(blueGreen(PreviewSpec{Mode: PreviewNone}), func(a *App) {
		a.Spec.Instances = Instances{Min: 2, Max: 5, Autoscale: true}
		a.Spec.Normalize()
	})
	zero := int32(0)
	a.Workloads = []Workload{
		{Slot: SlotGreen, Spec: a.Spec, Image: a.Image},
		{Slot: SlotBlue, Spec: a.Spec, Image: "old", Replicas: &zero},
	}
	a.ServeSlot = SlotGreen
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	if _, ok := objs["Deployment/checkout-green"]["spec"].(map[string]any)["replicas"]; ok {
		t.Error("the autoscaler should own the serving slot's count")
	}
	if got := objs["Deployment/checkout-blue"]["spec"].(map[string]any)["replicas"]; got != float64(0) {
		t.Errorf("stopped slot replicas = %v", got)
	}
	if got := mustJSON(t, objs["HorizontalPodAutoscaler/checkout"]["spec"].(map[string]any)["scaleTargetRef"]); !strings.Contains(got, `"name":"checkout-green"`) {
		t.Errorf("autoscaler target: %s", got)
	}
	if _, ok := objs["Service/checkout-preview"]; ok {
		t.Error("a preview Service without a candidate")
	}
}

func TestBlueGreenHeaderPreview(t *testing.T) {
	a := app(blueGreen(PreviewSpec{Mode: PreviewHeader, HeaderName: "X-Canary", HeaderValue: "yes"}), func(a *App) {
		a.CustomHosts = []string{"shop.example.org"}
	})
	slots(&a, nil)
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	route := objs["HTTPRoute/checkout-"+listenerID("checkout.apps.example.com")]
	rules := route["spec"].(map[string]any)["rules"].([]any)
	if len(rules) != 4 {
		t.Fatalf("want a header twin per path, got %d rules", len(rules))
	}
	got := mustJSON(t, rules)
	for _, want := range []string{
		`{"backendRefs":[{"name":"checkout-preview","port":8080}],"matches":[{"headers":[{"name":"X-Canary","type":"Exact","value":"yes"}],"path":{"type":"PathPrefix","value":"/"}}]}`,
		`"headers":[{"name":"X-Canary","type":"Exact","value":"yes"}],"path":{"type":"PathPrefix","value":"/api"}`,
		`{"backendRefs":[{"name":"checkout","port":8080}],"matches":[{"path":{"type":"PathPrefix","value":"/"}}]}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rules missing %s\n%s", want, got)
		}
	}
	// The twin keeps the path's filters.
	if strings.Count(got, "X-Forwarded-Prefix") != 2 {
		t.Errorf("filters not copied: %s", got)
	}
	// Verified custom hosts can be previewed by header too.
	custom := mustJSON(t, objs["HTTPRoute/checkout-"+listenerID("shop.example.org")])
	if !strings.Contains(custom, "checkout-preview") {
		t.Errorf("custom host has no preview: %s", custom)
	}
}

func TestBlueGreenSubdomainPreview(t *testing.T) {
	a := app(blueGreen(PreviewSpec{Mode: PreviewSubdomain, Suffix: "next"}), func(a *App) {
		a.CustomHosts = []string{"shop.example.org"}
	})
	slots(&a, func(s *AppSpec) {
		s.Routes = append(s.Routes, Route{Host: "checkout.apps.example.com", Path: "/v2"})
	})
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	host := "checkout-next.apps.example.com"
	route, ok := objs["HTTPRoute/checkout-preview-"+listenerID(host)]
	if !ok {
		t.Fatalf("no preview route for %s", host)
	}
	got := mustJSON(t, route["spec"])
	if !strings.Contains(got, `"hostnames":["`+host+`"]`) || strings.Count(got, `"name":"checkout-preview"`) != 3 {
		t.Errorf("preview route: %s", got)
	}
	// The candidate's own routes are previewed, here including its new /v2.
	if !strings.Contains(got, `"value":"/v2"`) {
		t.Errorf("candidate's new path not previewed: %s", got)
	}
	// The live route is untouched, and custom hosts get no preview subdomain.
	live := mustJSON(t, objs["HTTPRoute/checkout-"+listenerID("checkout.apps.example.com")])
	if strings.Contains(live, "checkout-preview") || strings.Contains(live, "/v2") {
		t.Errorf("live route changed: %s", live)
	}
	for key := range objs {
		if strings.Contains(key, listenerID(PreviewHost("shop.example.org", "next"))) {
			t.Errorf("custom host got a preview subdomain: %s", key)
		}
	}
	if hosts := a.Spec.PreviewHosts(); len(hosts) != 1 || hosts[0] != host {
		t.Errorf("preview hosts = %v", hosts)
	}
}

func TestMovingOntoSlotsServesBoth(t *testing.T) {
	a := app(blueGreen(PreviewSpec{Mode: PreviewNone}))
	legacy := Workload{Spec: a.Spec, Image: a.Image}
	legacy.Spec.Deploy = DeploySpec{}
	legacy.Spec.Normalize()
	blue := Workload{Slot: SlotBlue, Spec: a.Spec, Image: "ghcr.io/acme/checkout:2"}
	a.Spec = legacy.Spec
	a.Workloads, a.ServeSlot = []Workload{legacy, blue}, ""
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	for _, name := range []string{"Deployment/checkout", "Deployment/checkout-blue"} {
		if _, ok := objs[name]; !ok {
			t.Errorf("missing %s", name)
		}
	}
	if got := mustJSON(t, objs["Service/checkout"]["spec"].(map[string]any)["selector"]); got != `{"aduana.io/app":"checkout"}` {
		t.Errorf("service should reach both while moving: %s", got)
	}
	if got := mustJSON(t, objs["Deployment/checkout"]["spec"].(map[string]any)["selector"]); got != `{"matchLabels":{"aduana.io/app":"checkout"}}` {
		t.Errorf("the existing Deployment's selector changed: %s", got)
	}
}

func TestClaimedRoutesIncludePreviewHosts(t *testing.T) {
	s := AppSpec{Image: "nginx:1", Port: 8080, Routes: []Route{{Host: "a.apps.example.com", Path: "/api"}},
		Deploy: DeploySpec{Strategy: StrategyBlueGreen, BlueGreen: BlueGreenSpec{Preview: PreviewSpec{Mode: PreviewSubdomain}}}}
	s.Normalize()
	claimed := s.ClaimedRoutes()
	if len(claimed) != 2 || claimed[1].Key() != "a-preview.apps.example.com/api" {
		t.Fatalf("claimed: %v", claimed)
	}
}

func TestStoppedAppRunsNothing(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Instances = Instances{Min: 2, Max: 5, Autoscale: true, TargetCPU: 70}
		a.Spec.Normalize()
		a.Stopped = true
	})
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	if got := objs["Deployment/checkout"]["spec"].(map[string]any)["replicas"]; got != float64(0) {
		t.Fatalf("replicas = %v", got)
	}
	for _, kind := range []string{"HorizontalPodAutoscaler/checkout", "PodDisruptionBudget/checkout"} {
		if _, ok := objs[kind]; ok {
			t.Errorf("a stopped app keeps its %s", kind)
		}
	}
	// Blue/green slots stop too.
	b := app(blueGreen(PreviewSpec{Mode: PreviewNone}))
	slots(&b, nil)
	b.Stopped = true
	p, _ = EnvironmentBundle(env, []App{b}, "c1", 1)
	objs = decodeAll(t, p.Manifests)
	for _, name := range []string{"Deployment/checkout-blue", "Deployment/checkout-green"} {
		if got := objs[name]["spec"].(map[string]any)["replicas"]; got != float64(0) {
			t.Errorf("%s replicas = %v", name, got)
		}
	}
}

func TestStatefulNormalizesToOrderedRolling(t *testing.T) {
	s := AppSpec{Image: "nginx:1", Port: 8080, Deploy: DeploySpec{Workload: WorkloadStateful, Strategy: StrategyBlueGreen,
		Rolling: RollingSpec{MaxSurge: "1"}, BlueGreen: BlueGreenSpec{AutoPromote: true}}}
	s.Normalize()
	if d := s.Deploy; d.Strategy != StrategyRolling || d.Rolling != (RollingSpec{}) || d.BlueGreen != (BlueGreenSpec{}) {
		t.Fatalf("stateful: %+v", d)
	}
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	if got := s.Deploy.Summary(); got != "Stateful · rolling, one instance at a time" {
		t.Fatalf("summary: %q", got)
	}

	// Stateless is kept empty, so specs saved before the setting existed don't change.
	s = AppSpec{Image: "nginx:1", Deploy: DeploySpec{Workload: WorkloadStateless}}
	s.Normalize()
	if s.Deploy.Workload != "" {
		t.Fatalf("stateless: %q", s.Deploy.Workload)
	}
}

func TestStatefulValidation(t *testing.T) {
	for _, c := range []struct {
		deploy DeploySpec
		want   string
	}{
		{DeploySpec{Workload: WorkloadStateful, Strategy: StrategyRecreate}, "choose Rolling"},
		{DeploySpec{Workload: WorkloadStateful, Strategy: StrategyBlueGreen}, "choose Rolling"},
		{DeploySpec{Workload: "daemon", Strategy: StrategyRolling}, "isn't a workload type"},
	} {
		// Not normalized: what an unchecked client could send.
		if err := c.deploy.validate(&AppSpec{Port: 8080}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: got %v, want %q", c.deploy, err, c.want)
		}
	}
}

func TestStatefulRendersAStatefulSet(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Deploy = DeploySpec{Workload: WorkloadStateful}
		a.Spec.Instances = Instances{Min: 2, Max: 4, Autoscale: true, TargetCPU: 70}
		a.Spec.Normalize()
	})
	if err := a.Spec.Validate(nil); err != nil {
		t.Fatal(err)
	}
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	if _, ok := objs["Deployment/checkout"]; ok {
		t.Fatal("a stateful app still renders a Deployment")
	}
	sts, ok := objs["StatefulSet/checkout"]
	if !ok {
		t.Fatal("no StatefulSet")
	}
	spec := sts["spec"].(map[string]any)
	if spec["serviceName"] != "checkout-headless" || spec["podManagementPolicy"] != "OrderedReady" {
		t.Fatalf("statefulset: %s", mustJSON(t, spec))
	}
	if got := mustJSON(t, spec["updateStrategy"]); got != `{"type":"RollingUpdate"}` {
		t.Fatalf("update strategy: %s", got)
	}
	if _, ok := spec["strategy"]; ok {
		t.Fatal("a StatefulSet has no Deployment strategy")
	}
	svc := objs["Service/checkout-headless"]["spec"].(map[string]any)
	if svc["clusterIP"] != "None" || svc["publishNotReadyAddresses"] != true {
		t.Fatalf("headless service: %s", mustJSON(t, svc))
	}
	if _, ok := objs["Service/checkout"]; !ok {
		t.Fatal("the app's own Service is gone")
	}
	if got := mustJSON(t, objs["HorizontalPodAutoscaler/checkout"]["spec"].(map[string]any)["scaleTargetRef"]); got != `{"apiVersion":"apps/v1","kind":"StatefulSet","name":"checkout"}` {
		t.Fatalf("autoscaler target: %s", got)
	}
	if _, ok := objs["NetworkPolicy/checkout-peers"]; !ok {
		t.Fatal("instances can't reach each other")
	}

	// Stateless apps render none of it.
	p, _ = EnvironmentBundle(env, []App{app()}, "c1", 1)
	objs = decodeAll(t, p.Manifests)
	for _, k := range []string{"StatefulSet/checkout", "Service/checkout-headless", "NetworkPolicy/checkout-peers"} {
		if _, ok := objs[k]; ok {
			t.Errorf("stateless app renders %s", k)
		}
	}
}

func TestStatefulInstancesCanStartTogether(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Deploy = DeploySpec{Workload: WorkloadStateful, StartOrder: StartParallel}
		a.Spec.Normalize()
	})
	if err := a.Spec.Validate(nil); err != nil {
		t.Fatal(err)
	}
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	spec := decodeAll(t, p.Manifests)["StatefulSet/checkout"]["spec"].(map[string]any)
	if spec["podManagementPolicy"] != "Parallel" || spec["updateStrategy"].(map[string]any)["type"] != "RollingUpdate" {
		t.Fatalf("spec: %v", spec)
	}
	if got := a.Spec.Deploy.Summary(); got != "Stateful · instances start together, update one at a time" {
		t.Fatalf("summary: %q", got)
	}
	// It means nothing for a stateless app, and ordered is the default kept empty.
	for _, d := range []DeploySpec{{StartOrder: StartParallel}, {Workload: WorkloadStateful, StartOrder: StartOrdered}} {
		d.normalize()
		if d.StartOrder != "" {
			t.Errorf("%+v kept a start order", d)
		}
	}
	bad := DeploySpec{Workload: WorkloadStateful, StartOrder: "random"}
	if err := bad.validate(&AppSpec{}); err == nil {
		t.Error("an unknown start order was accepted")
	}
}
