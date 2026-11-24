package render

import (
	"encoding/json"
	"strings"
	"testing"
)

func deploymentPod(t *testing.T, objs map[string]map[string]any) (pod, container, sc map[string]any) {
	t.Helper()
	tmpl := objs["Deployment/checkout"]["spec"].(map[string]any)["template"].(map[string]any)
	pod = tmpl["spec"].(map[string]any)
	container = pod["containers"].([]any)[0].(map[string]any)
	return pod, container, container["securityContext"].(map[string]any)
}

func TestDefaultSecurityMatchesLockedDownManifests(t *testing.T) {
	p, err := EnvironmentBundle(env, []App{app()}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	pod, _, sc := deploymentPod(t, objs)
	if sc["seccompProfile"].(map[string]any)["type"] != "RuntimeDefault" || sc["readOnlyRootFilesystem"] != nil || sc["privileged"] != nil {
		t.Fatalf("security context: %v", sc)
	}
	if caps := sc["capabilities"].(map[string]any); caps["add"] != nil || caps["drop"].([]any)[0] != "ALL" {
		t.Fatalf("capabilities: %v", caps)
	}
	if objs["ServiceAccount/checkout"]["automountServiceAccountToken"] != false || pod["automountServiceAccountToken"] != nil {
		t.Fatal("service account token is mounted by default")
	}
	if _, ok := objs["NetworkPolicy/checkout-ingress"]; ok {
		t.Fatal("ingress policy rendered by default")
	}
	if _, ok := objs["NetworkPolicy/checkout-egress"]; !ok {
		t.Fatal("egress isn't restricted by default")
	}
}

func TestOldRevisionsGetDefaultSecurity(t *testing.T) {
	var s AppSpec
	if err := json.Unmarshal([]byte(`{"image":"nginx","port":80}`), &s); err != nil {
		t.Fatal(err)
	}
	s.Normalize()
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	if s.Security.SeccompProfile != SeccompRuntimeDefault || s.Security.RunAsRoot || !s.Network.EgressRestricted {
		t.Fatalf("defaults: %+v %+v", s.Security, s.Network)
	}
}

func TestSecuritySettingsRender(t *testing.T) {
	uid, fs := int64(1000), int64(2000)
	a := app(func(a *App) {
		a.Spec.Security = SecuritySpec{
			RunAsUser: &uid, FSGroup: &fs, ReadOnlyRootFilesystem: true,
			AddCapabilities: []string{"NET_BIND_SERVICE"}, AutomountServiceAccountToken: true,
		}
	})
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	pod, c, sc := deploymentPod(t, objs)
	if sc["runAsUser"] != float64(1000) || sc["readOnlyRootFilesystem"] != true {
		t.Fatalf("security context: %v", sc)
	}
	if sc["capabilities"].(map[string]any)["add"].([]any)[0] != "NET_BIND_SERVICE" {
		t.Fatalf("capabilities: %v", sc["capabilities"])
	}
	if pod["securityContext"].(map[string]any)["fsGroup"] != float64(2000) || pod["automountServiceAccountToken"] != true {
		t.Fatalf("pod: %v", pod)
	}
	if c["volumeMounts"] == nil || pod["volumes"] == nil {
		t.Fatal("read-only root filesystem has no writable /tmp")
	}
	if objs["ServiceAccount/checkout"]["automountServiceAccountToken"] != true {
		t.Fatal("service account token not mounted")
	}
}

func TestSecurityValidation(t *testing.T) {
	zero := int64(0)
	bad := map[string]func(*AppSpec){
		"root":       func(s *AppSpec) { s.Security.RunAsRoot = true },
		"uid 0":      func(s *AppSpec) { s.Security.RunAsUser = &zero },
		"privileged": func(s *AppSpec) { s.Security.Privileged = true },
		"escalation": func(s *AppSpec) { s.Security.AllowPrivilegeEscalation = true },
		"unconfined": func(s *AppSpec) { s.Security.SeccompProfile = SeccompUnconfined },
		"sys_admin":  func(s *AppSpec) { s.Security.AddCapabilities = []string{"SYS_ADMIN"} },
		"unknown":    func(s *AppSpec) { s.Security.AddCapabilities = []string{"FLY"} },
	}
	for name, mutate := range bad {
		s := AppSpec{Image: "nginx"}
		mutate(&s)
		s.Normalize()
		if err := s.Validate(nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := AppSpec{Image: "nginx", Security: SecuritySpec{AddCapabilities: []string{"cap_net_bind_service"}}}
	s.Normalize()
	if err := s.Validate(nil); err != nil || s.Security.AddCapabilities[0] != "NET_BIND_SERVICE" {
		t.Fatalf("NET_BIND_SERVICE: %v %v", err, s.Security.AddCapabilities)
	}
}

func TestResourcesHaveNoCPULimitAndGuaranteedMemory(t *testing.T) {
	for _, size := range []Resources{DefaultResources, {CPU: "1500m", Memory: "1536Mi"}, {CPU: "4", Memory: "8Gi"}} {
		want := size.Memory
		a := app(func(a *App) { a.Spec.Resources = size })
		p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
		if err != nil {
			t.Fatal(err)
		}
		objs := decodeAll(t, p.Manifests)
		_, c, _ := deploymentPod(t, objs)
		res := c["resources"].(map[string]any)
		req, lim := res["requests"].(map[string]any), res["limits"].(map[string]any)
		if lim["cpu"] != nil || req["cpu"] != size.CPU || req["memory"] != want || lim["memory"] != want {
			t.Fatalf("%s resources: %v", size, res)
		}
		def := objs["LimitRange/aduana"]["spec"].(map[string]any)["limits"].([]any)[0].(map[string]any)["default"].(map[string]any)
		if def["cpu"] != nil {
			t.Fatalf("LimitRange sets a default CPU limit: %v", def)
		}
	}
}

func TestRestartStampsThePodTemplate(t *testing.T) {
	annotations := func(a App) map[string]any {
		p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := decodeAll(t, p.Manifests)["Deployment/checkout"]["spec"].(map[string]any)["template"].(map[string]any)
		return tmpl["metadata"].(map[string]any)["annotations"].(map[string]any)
	}
	if _, ok := annotations(app())["kubectl.kubernetes.io/restartedAt"]; ok {
		t.Fatal("restart annotation without a restart")
	}
	got := annotations(app(func(a *App) { a.RestartedAt = "2026-11-11T10:00:00Z" }))
	if got["kubectl.kubernetes.io/restartedAt"] != "2026-11-11T10:00:00Z" {
		t.Fatalf("annotations: %v", got)
	}
}

func TestExtraPorts(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Ports = []AppPort{{Name: "grpc", Port: 9090, Protocol: "TCP"}, {Name: "metrics-udp", Port: 8125, Protocol: "UDP"}}
	})
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	_, c, _ := deploymentPod(t, objs)
	if len(c["ports"].([]any)) != 3 {
		t.Fatalf("container ports: %v", c["ports"])
	}
	svc := objs["Service/checkout"]["spec"].(map[string]any)["ports"].([]any)
	if len(svc) != 3 || svc[1].(map[string]any)["port"] != float64(9090) || svc[2].(map[string]any)["protocol"] != "UDP" {
		t.Fatalf("service ports: %v", svc)
	}
	bad := [][]AppPort{
		{{Name: "http", Port: 9000}},
		{{Name: "a", Port: 9000}, {Name: "a", Port: 9001}},
		{{Name: "dup", Port: 8080}}, // the main port
		{{Name: "Bad Name", Port: 9000}},
		{{Name: "x", Port: 70000}},
		{{Name: "x", Port: 9000, Protocol: "SCTP"}},
	}
	for _, ports := range bad {
		s := AppSpec{Image: "nginx", Port: DefaultPort, Ports: ports}
		s.Normalize()
		if err := s.Validate(nil); err == nil {
			t.Errorf("accepted %+v", ports)
		}
	}
	ok := AppSpec{Image: "nginx", Port: DefaultPort, Ports: []AppPort{{Name: "dns", Port: 8080, Protocol: "udp"}}}
	ok.Normalize()
	if err := ok.Validate(nil); err != nil {
		t.Fatalf("UDP on the main port's number: %v", err)
	}
}

func TestRouteToExtraPort(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Ports = []AppPort{{Name: "admin", Port: 9000, Protocol: "TCP"}}
		a.Spec.Routes = []Route{{Host: "shop.apps.example.com", Path: "/"}, {Host: "shop.apps.example.com", Path: "/admin", Port: "admin"}}
	})
	if err := a.Spec.Validate([]string{"apps.example.com"}); err != nil {
		t.Fatal(err)
	}
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	var route map[string]any
	for k, o := range objs {
		if strings.HasPrefix(k, "HTTPRoute/") {
			route = o
		}
	}
	rules := route["spec"].(map[string]any)["rules"].([]any)
	ports := map[string]float64{}
	for _, r := range rules {
		r := r.(map[string]any)
		path := r["matches"].([]any)[0].(map[string]any)["path"].(map[string]any)["value"].(string)
		ports[path] = r["backendRefs"].([]any)[0].(map[string]any)["port"].(float64)
	}
	if ports["/"] != 8080 || ports["/admin"] != 9000 { // The Service uses the container's port
		t.Fatalf("backend ports: %v", ports)
	}
	public := objs["NetworkPolicy/checkout-public"]["spec"].(map[string]any)["ingress"].([]any)[0].(map[string]any)["ports"].([]any)
	if len(public) != 2 {
		t.Fatalf("public policy ports: %v", public)
	}

	for _, bad := range []Route{{Host: "x.apps.example.com", Path: "/", Port: "nope"}} {
		s := AppSpec{Image: "nginx", Ports: []AppPort{{Name: "dns", Port: 53, Protocol: "UDP"}}, Routes: []Route{bad, {Host: "y.apps.example.com", Path: "/", Port: "dns"}}}
		s.Normalize()
		if err := s.Validate([]string{"apps.example.com"}); err == nil {
			t.Error("route to a missing port accepted")
		}
		s.Routes = s.Routes[1:]
		if err := s.Validate([]string{"apps.example.com"}); err == nil {
			t.Error("route to a UDP port accepted")
		}
	}
}

func TestAppSecurityOverrides(t *testing.T) {
	low, ok := int64(99), int64(1000)
	s := AppSpec{Image: "nginx", AppSecurity: AppSecurity{User: &low}}
	s.Normalize()
	if err := s.Validate(nil); err == nil {
		t.Fatal("user 99 was allowed")
	}
	edge := int64(MinAppID)
	s.AppSecurity = AppSecurity{User: &edge, Group: &edge, FSGroup: &edge}
	if err := s.Validate(nil); err != nil {
		t.Fatalf("ID 100 rejected: %v", err)
	}
	s.AppSecurity = AppSecurity{User: &ok, FSGroup: &ok, ReadOnlyRootFilesystem: true}
	if err := s.Validate(nil); err != nil {
		t.Fatal(err)
	}
	sec := s.AppSecurity.Effective()
	if *sec.RunAsUser != 1000 || sec.RunAsGroup != nil || *sec.FSGroup != 1000 || !sec.ReadOnlyRootFilesystem || sec.SeccompProfile != SeccompRuntimeDefault {
		t.Fatalf("effective: %+v", sec)
	}
}
