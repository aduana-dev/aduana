package render

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeAll(t *testing.T, manifests [][]byte) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, m := range manifests {
		var o map[string]any
		if err := json.Unmarshal(m, &o); err != nil {
			t.Fatal(err)
		}
		name := o["metadata"].(map[string]any)["name"].(string)
		out[o["kind"].(string)+"/"+name] = o
	}
	return out
}

var env = Environment{ID: "env-1", Project: "shop", Name: "staging", Namespace: "shop-staging", GatewayFrom: "gw-system"}

func app(mutate ...func(*App)) App {
	a := App{ID: "app-1", Name: "checkout", Image: "ghcr.io/acme/checkout:1"}
	a.Spec = AppSpec{Image: a.Image, Port: DefaultPort}
	a.Spec.Normalize()
	for _, m := range mutate {
		m(&a)
	}
	return a
}

func TestEnvironmentIsLockedDownByDefault(t *testing.T) {
	p, err := EnvironmentBundle(env, []App{app()}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	ns := objs["Namespace/shop-staging"]["metadata"].(map[string]any)["labels"].(map[string]any)
	if ns["pod-security.kubernetes.io/enforce"] != "restricted" || ns[labelManaged] != "true" {
		t.Fatalf("namespace labels: %v", ns)
	}
	if _, ok := objs["NetworkPolicy/default-deny-ingress"]; !ok {
		t.Fatal("no default-deny policy")
	}
	for key := range objs {
		if strings.HasPrefix(key, "HTTPRoute/") {
			t.Fatal("app without a route got an HTTPRoute")
		}
	}
	tmpl := objs["Deployment/checkout"]["spec"].(map[string]any)["template"].(map[string]any)
	c := tmpl["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	sc := c["securityContext"].(map[string]any)
	if sc["runAsNonRoot"] != true || sc["allowPrivilegeEscalation"] != false {
		t.Fatalf("security context: %v", sc)
	}
	for key, o := range objs {
		labels := o["metadata"].(map[string]any)["labels"].(map[string]any)
		if labels[labelManaged] != "true" || labels[labelScope] != "env-1" {
			t.Errorf("%s is missing ownership labels: %v", key, labels)
		}
	}
}

func TestSecretValuesNeverEnterBundles(t *testing.T) {
	a := app(func(a *App) { a.Secrets = []Secret{{ID: "s1", Name: "API_KEY", Version: 3}} })
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.SecretRefs) != 1 || p.SecretRefs[0].Entries["API_KEY"] != "s1:3" {
		t.Fatalf("refs: %v", p.SecretRefs)
	}
	for _, m := range p.Manifests {
		if strings.Contains(string(m), `"kind":"Secret"`) {
			t.Fatal("a Secret object was rendered into the bundle")
		}
	}
}

func TestConfigHashRollsOnSecretVersionAndVariables(t *testing.T) {
	base := app(func(a *App) { a.Secrets = []Secret{{ID: "s1", Name: "K", Version: 1}} })
	bumped := app(func(a *App) { a.Secrets = []Secret{{ID: "s1", Name: "K", Version: 2}} })
	if configHash(base, "") == configHash(bumped, "") {
		t.Fatal("a new secret version didn't change the hash")
	}
	withVar := app(func(a *App) {
		a.Secrets = []Secret{{ID: "s1", Name: "K", Version: 1}}
		a.Spec.Variables = map[string]string{"A": "1"}
	})
	if configHash(base, "") == configHash(withVar, "") {
		t.Fatal("a new variable didn't change the hash")
	}
}

func TestPublicURLOpensOnlyThatApp(t *testing.T) {
	a := app(func(a *App) { a.Spec.Routes = []Route{{Host: "shop.apps.test", Path: "/"}} })
	p, _ := EnvironmentBundle(env, []App{a}, "c1", 1)
	objs := decodeAll(t, p.Manifests)
	route := objs["HTTPRoute/checkout-"+listenerID("shop.apps.test")]["spec"].(map[string]any)
	if route["hostnames"].([]any)[0] != "shop.apps.test" {
		t.Fatalf("route: %v", route)
	}
	np := objs["NetworkPolicy/checkout-public"]["spec"].(map[string]any)
	if !strings.Contains(mustJSON(t, np), "gw-system") || !strings.Contains(mustJSON(t, np["podSelector"]), "checkout") {
		t.Fatalf("policy: %v", np)
	}
}

func TestAutoscalingOwnsReplicas(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Instances = Instances{Min: 2, Max: 6, Autoscale: true}
		a.Spec.Normalize()
	})
	p, _ := EnvironmentBundle(env, []App{a}, "c1", 1)
	objs := decodeAll(t, p.Manifests)
	hpa, ok := objs["HorizontalPodAutoscaler/checkout"]
	if !ok {
		t.Fatal("no autoscaler")
	}
	if got := mustJSON(t, hpa["spec"]); !strings.Contains(got, `"averageUtilization":75`) || !strings.Contains(got, `"stabilizationWindowSeconds":300`) {
		t.Fatalf("autoscaler defaults: %s", got)
	}
	if _, ok := objs["Deployment/checkout"]["spec"].(map[string]any)["replicas"]; ok {
		t.Fatal("deployment fights the autoscaler over replicas")
	}
}

func TestClusterBundleListenerNamesAreStable(t *testing.T) {
	one, _ := ClusterBundle("c1", "gc", "issuer", []string{"a.test"}, nil, 1)
	two, _ := ClusterBundle("c1", "gc", "issuer", []string{"b.test", "a.test"}, nil, 2)
	first := decodeAll(t, one.Manifests)["Gateway/aduana"]
	second := decodeAll(t, two.Manifests)["Gateway/aduana"]
	name := first["spec"].(map[string]any)["listeners"].([]any)[0].(map[string]any)["name"]
	if !strings.Contains(mustJSON(t, second), name.(string)) {
		t.Fatal("adding a domain renamed an existing listener")
	}
}

func TestValidate(t *testing.T) {
	domains := []string{"apps.test"}
	good := AppSpec{Image: "nginx:1", Port: DefaultPort, Routes: []Route{{Host: "web.apps.test", Path: "/"}}, Variables: map[string]string{"A_B": "1"}}
	good.Normalize()
	if err := good.Validate(domains); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*AppSpec){
		"no image":       func(s *AppSpec) { s.Image = "" },
		"shell in image": func(s *AppSpec) { s.Image = "nginx; rm" },
		"bad port":       func(s *AppSpec) { s.Port = 70000 },
		"min above max":  func(s *AppSpec) { s.Instances = Instances{Min: 5, Max: 2, Autoscale: true, TargetCPU: 75} },
		"too many":       func(s *AppSpec) { s.Instances = Instances{Min: 1, Max: 51, Autoscale: true, TargetCPU: 75} },
		"too many fixed": func(s *AppSpec) { s.Instances = Instances{Min: 51, Max: 51} },
		"autoscale flat": func(s *AppSpec) { s.Instances = Instances{Min: 3, Max: 3, Autoscale: true, TargetCPU: 75} },
		"cpu target":     func(s *AppSpec) { s.Instances = Instances{Min: 1, Max: 3, Autoscale: true, TargetCPU: 99} },
		"memory target":  func(s *AppSpec) { s.Instances = Instances{Min: 1, Max: 3, Autoscale: true, TargetMemory: 5} },
		"scale by none":  func(s *AppSpec) { s.Instances = Instances{Min: 1, Max: 3, Autoscale: true} },
		"keep all":       func(s *AppSpec) { s.Availability = AvailabilitySpec{Mode: AvailabilityCount, Value: 1} },
		"keep too many": func(s *AppSpec) {
			s.Instances = Instances{Min: 3, Max: 3}
			s.Availability = AvailabilitySpec{Mode: AvailabilityCount, Value: 3}
		},
		"keep 100%":       func(s *AppSpec) { s.Availability = AvailabilitySpec{Mode: AvailabilityPercent, Value: 100} },
		"unknown avail":   func(s *AppSpec) { s.Availability = AvailabilitySpec{Mode: "always"} },
		"unknown cpu":     func(s *AppSpec) { s.Resources.CPU = "750m" },
		"unknown memory":  func(s *AppSpec) { s.Resources.Memory = "300Mi" },
		"bad variable":    func(s *AppSpec) { s.Variables = map[string]string{"A-B": "1"} },
		"foreign domain":  func(s *AppSpec) { s.Routes = []Route{{Host: "web.evil.test", Path: "/"}} },
		"two labels deep": func(s *AppSpec) { s.Routes = []Route{{Host: "a.b.apps.test", Path: "/"}} },
		"bare domain":     func(s *AppSpec) { s.Routes = []Route{{Host: "apps.test", Path: "/"}} },
		"bad path":        func(s *AppSpec) { s.Routes = []Route{{Host: "web.apps.test", Path: "/a b"}} },
		"twice": func(s *AppSpec) {
			s.Routes = []Route{{Host: "web.apps.test", Path: "/a"}, {Host: "web.apps.test", Path: "/a"}}
		},
		"bad health path": func(s *AppSpec) { s.Health = HealthSpec{Type: "http", Path: "healthz"}; s.Normalize() },
		"empty exec":      func(s *AppSpec) { s.Health = HealthSpec{Type: "exec"}; s.Normalize() },
		"unknown health":  func(s *AppSpec) { s.Health = HealthSpec{Type: "grpc"}; s.Normalize() },
	} {
		s := good
		mutate(&s)
		if err := s.Validate(domains); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCommandOverride(t *testing.T) {
	good := AppSpec{Image: "nginx:1", Port: 8080, Instances: Instances{Min: 1, Max: 1}, Resources: DefaultResources, Command: []string{"node", "server.js", "--port=8080"}}
	if err := good.Validate(nil); err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.Command = []string{" ", "x"}
	if bad.Validate(nil) == nil {
		t.Fatal("blank program accepted")
	}
}

func TestReferencesResolveInTheCluster(t *testing.T) {
	db := app(func(a *App) {
		a.ID, a.Name = "app-db", "db"
		a.Spec.Variables = map[string]string{"PGUSER": "shop"}
		a.Secrets = []Secret{{ID: "s1", Name: "PGPASSWORD", Version: 3}}
	})
	web := app(func(a *App) {
		a.Spec.Variables = map[string]string{
			"DB_USER":      "${{ db.PGUSER }}",
			"DATABASE_URL": "postgres://${{db.PGUSER}}:${{ db.PGPASSWORD }}@db/$(literal)",
			"PLAIN":        "x",
		}
	})
	p, err := EnvironmentBundle(env, []App{db, web}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	cm := objs["ConfigMap/checkout"]["data"].(map[string]any)
	if _, ok := cm["DATABASE_URL"]; ok || cm["PLAIN"] != "x" {
		t.Fatalf("configmap: %v", cm)
	}
	tmpl := objs["Deployment/checkout"]["spec"].(map[string]any)["template"].(map[string]any)
	c := tmpl["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	raw, _ := json.Marshal(c["env"])
	want := `[{"name":"ADUANA_REF_1","valueFrom":{"configMapKeyRef":{"key":"PGUSER","name":"db"}}},` +
		`{"name":"ADUANA_REF_2","valueFrom":{"secretKeyRef":{"key":"PGPASSWORD","name":"db"}}},` +
		`{"name":"DATABASE_URL","value":"postgres://$(ADUANA_REF_1):$(ADUANA_REF_2)@db/$$(literal)"},` +
		`{"name":"DB_USER","valueFrom":{"configMapKeyRef":{"key":"PGUSER","name":"db"}}}]`
	if string(raw) != want {
		t.Fatalf("env:\n%s\nwant\n%s", raw, want)
	}

	// A new secret version in the referenced app rolls the referencing app.
	before := tmpl["metadata"].(map[string]any)["annotations"].(map[string]any)["aduana.io/config-hash"]
	db.Secrets[0].Version = 4
	p2, _ := EnvironmentBundle(env, []App{db, web}, "c1", 2)
	tmpl2 := decodeAll(t, p2.Manifests)["Deployment/checkout"]["spec"].(map[string]any)["template"].(map[string]any)
	if tmpl2["metadata"].(map[string]any)["annotations"].(map[string]any)["aduana.io/config-hash"] == before {
		t.Fatal("hash didn't change with the referenced secret")
	}

	for _, bad := range []string{"${{ nope.X }}", "${{ db.MISSING }}"} {
		w := app(func(a *App) { a.Spec.Variables = map[string]string{"V": bad} })
		if _, err := EnvironmentBundle(env, []App{db, w}, "c1", 1); err == nil {
			t.Errorf("%s rendered", bad)
		}
	}
}

func TestPathRoutesShareAHostAcrossApps(t *testing.T) {
	site := app(func(a *App) {
		a.ID, a.Name = "app-site", "site"
		a.Spec.Routes = []Route{{Host: "www.apps.test", Path: "/"}}
	})
	other := app(func(a *App) {
		a.Spec.Routes = []Route{{Host: "www.apps.test", Path: "/other", StripPrefix: true}, {Host: "api.apps.test", Path: "/"}}
	})
	p, err := EnvironmentBundle(env, []App{site, other}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	www := objs["HTTPRoute/checkout-"+listenerID("www.apps.test")]["spec"].(map[string]any)
	got := mustJSON(t, www["rules"])
	want := `[{"backendRefs":[{"name":"checkout","port":8080}],"filters":[{"type":"URLRewrite","urlRewrite":{"path":{"replacePrefixMatch":"/","type":"ReplacePrefixMatch"}}},` +
		`{"requestHeaderModifier":{"set":[{"name":"X-Forwarded-Prefix","value":"/other"}]},"type":"RequestHeaderModifier"}],"matches":[{"path":{"type":"PathPrefix","value":"/other"}}]}]`
	if got != want {
		t.Fatalf("rules:\n%s\nwant\n%s", got, want)
	}
	if _, ok := objs["HTTPRoute/checkout-"+listenerID("api.apps.test")]; !ok {
		t.Fatal("no route for the second host")
	}
	if _, ok := objs["HTTPRoute/site-"+listenerID("www.apps.test")]; !ok {
		t.Fatal("no route for the site")
	}
}

func TestOldRevisionsReadAsRoutes(t *testing.T) {
	var s AppSpec
	if err := json.Unmarshal([]byte(`{"image":"nginx:1","publicUrls":["web.apps.test"]}`), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Routes) != 1 || s.Routes[0] != (Route{Host: "web.apps.test", Path: "/"}) {
		t.Fatalf("routes: %+v", s.Routes)
	}
	for in, want := range map[string]string{"": "/", "/": "/", "api/": "/api", "//a//b/": "/a/b"} {
		if got := NormalizePath(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestLegacySizeBecomesResources(t *testing.T) {
	var s AppSpec
	if err := json.Unmarshal([]byte(`{"image":"nginx","size":"medium"}`), &s); err != nil {
		t.Fatal(err)
	}
	s.Normalize()
	if s.Resources != (Resources{CPU: "250m", Memory: "512Mi"}) {
		t.Fatalf("medium became %+v", s.Resources)
	}
	var fresh AppSpec
	fresh.Normalize()
	if fresh.Resources != DefaultResources {
		t.Fatalf("default resources: %+v", fresh.Resources)
	}
}

func TestNetworkingOff(t *testing.T) {
	var s AppSpec
	if err := json.Unmarshal([]byte(`{"image":"nginx"}`), &s); err != nil || s.Port != DefaultPort {
		t.Fatalf("a spec without a port keeps 8080: %d %v", s.Port, err)
	}
	if err := json.Unmarshal([]byte(`{"image":"nginx","port":0}`), &s); err != nil || s.Networking() {
		t.Fatalf("port 0 turns networking off: %d %v", s.Port, err)
	}
	a := app(func(a *App) { a.Spec.Port = 0; a.CustomHosts = []string{"shop.example.com"} })
	if err := a.Spec.Validate(nil); err != nil {
		t.Fatal(err)
	}
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	if objs["Service/checkout"] != nil {
		t.Fatal("an app without networking got a Service")
	}
	for k := range objs {
		if strings.HasPrefix(k, "HTTPRoute/") {
			t.Fatalf("an app without networking got %s", k)
		}
	}
	if _, c, _ := deploymentPod(t, objs); len(c["ports"].([]any)) != 0 {
		t.Fatalf("container ports: %v", c["ports"])
	}
	for name, mutate := range map[string]func(*AppSpec){
		"route":      func(s *AppSpec) { s.Routes = []Route{{Host: "web.apps.test", Path: "/"}} },
		"extra port": func(s *AppSpec) { s.Ports = []AppPort{{Name: "grpc", Port: 9090}} },
		"http check": func(s *AppSpec) { s.Health = HealthSpec{Type: HealthHTTP, Path: "/"}; s.Normalize() },
	} {
		s := a.Spec
		mutate(&s)
		if s.Validate([]string{"apps.test"}) == nil {
			t.Errorf("%s accepted without networking", name)
		}
	}
}

func TestLegacyRangeTurnsAutoscalingOn(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"image":"a","instances":{"min":2,"max":5}}`:                   true,
		`{"image":"a","instances":{"min":2,"max":2}}`:                   false,
		`{"image":"a","instances":{"min":2,"max":5,"autoscale":false}}`: false,
	} {
		var s AppSpec
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatal(err)
		}
		s.Normalize()
		if s.Instances.Autoscale != want {
			t.Errorf("%s: autoscale=%v", raw, s.Instances.Autoscale)
		}
		if !want && s.Instances.Max != s.Instances.Min {
			t.Errorf("%s: fixed count kept max %d", raw, s.Instances.Max)
		}
	}
}

func TestAvailabilityBudgets(t *testing.T) {
	for _, c := range []struct {
		spec      AvailabilitySpec
		instances int32
		want      string // "" for no budget
	}{
		{AvailabilitySpec{Mode: AvailabilityNone}, 3, ""},
		{AvailabilitySpec{}, 3, `"maxUnavailable":1`}, // The default protects several instances
		{AvailabilitySpec{}, 1, ""},                   // and leaves a single one alone
		{AvailabilitySpec{Mode: AvailabilityOneAtATime}, 3, `"maxUnavailable":1`},
		{AvailabilitySpec{Mode: AvailabilityPercent, Value: 70}, 3, `"maxUnavailable":"30%"`},
		{AvailabilitySpec{Mode: AvailabilityCount, Value: 2}, 3, `"minAvailable":2`},
	} {
		a := app(func(a *App) {
			a.Spec.Instances = Instances{Min: c.instances, Max: c.instances}
			a.Spec.Availability = c.spec
			a.Spec.Normalize()
		})
		p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
		if err != nil {
			t.Fatal(err)
		}
		pdb, ok := decodeAll(t, p.Manifests)["PodDisruptionBudget/checkout"]
		if c.want == "" {
			if ok {
				t.Errorf("%+v with %d: unexpected budget", c.spec, c.instances)
			}
			continue
		}
		if !ok || !strings.Contains(mustJSON(t, pdb["spec"]), c.want) || !strings.Contains(mustJSON(t, pdb["spec"]), `"aduana.io/app":"checkout"`) {
			t.Errorf("%+v with %d: got %v", c.spec, c.instances, pdb)
		}
	}
}

func TestAutoscalingByMemory(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Instances = Instances{Min: 2, Max: 6, Autoscale: true, TargetMemory: 80}
		a.Spec.Normalize()
	})
	if err := a.Spec.Validate(nil); err != nil {
		t.Fatal(err)
	}
	p, _ := EnvironmentBundle(env, []App{a}, "c1", 1)
	got := mustJSON(t, decodeAll(t, p.Manifests)["HorizontalPodAutoscaler/checkout"]["spec"])
	if !strings.Contains(got, `"name":"memory"`) || strings.Contains(got, `"name":"cpu"`) {
		t.Fatalf("memory only: %s", got)
	}
}
