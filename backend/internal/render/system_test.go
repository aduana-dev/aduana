package render

import (
	"encoding/json"
	"strings"
	"testing"
)

// userEnv is a container's env entries without the system variables.
func userEnv(c map[string]any) []any {
	var out []any
	list, _ := c["env"].([]any)
	for _, e := range list {
		if !IsSystemVariable(e.(map[string]any)["name"].(string)) {
			out = append(out, e)
		}
	}
	return out
}

func containerOf(t *testing.T, objs map[string]map[string]any, key string) map[string]any {
	t.Helper()
	tmpl := objs[key]["spec"].(map[string]any)["template"].(map[string]any)
	return tmpl["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
}

func envValues(c map[string]any) map[string]string {
	out := map[string]string{}
	list, _ := c["env"].([]any)
	for _, e := range list {
		m := e.(map[string]any)
		if v, ok := m["value"].(string); ok {
			out[m["name"].(string)] = v
		}
	}
	return out
}

var sysEnv = Environment{ID: "env-1", Project: "shop", ProjectID: "proj-1", ProjectName: "Shop $(x)", Name: "staging", Namespace: "shop-staging"}

func TestSystemVariablesAreSet(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Routes = []Route{{Host: "shop.apps.example.com", Path: "/"}, {Host: "other.apps.example.com", Path: "/"}}
	})
	p, err := EnvironmentBundle(sysEnv, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	got := envValues(containerOf(t, decodeAll(t, p.Manifests), "Deployment/checkout"))
	want := map[string]string{
		"E_PRIVATE_DOMAIN": "checkout.shop-staging.svc.cluster.local",
		"E_PROJECT_NAME": "Shop $$(x)", "E_PROJECT_ID": "proj-1", "E_ENVIRONMENT_NAME": "staging",
		"E_ENVIRONMENT_ID": "env-1", "E_APP_NAME": "checkout", "E_APP_ID": "app-1", "E_APP_NAMESPACE": "shop-staging",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if _, ok := got["E_PUBLIC_DOMAIN"]; ok {
		t.Error("there is no public domain variable: endpoints must never restart the app")
	}
}

func TestExternalEndpointsDontRestartTheApp(t *testing.T) {
	template := func(routes []Route) string {
		p, err := EnvironmentBundle(sysEnv, []App{app(func(a *App) { a.Spec.Routes = routes })}, "c1", 1)
		if err != nil {
			t.Fatal(err)
		}
		return mustJSON(t, decodeAll(t, p.Manifests)["Deployment/checkout"]["spec"].(map[string]any)["template"])
	}
	if template(nil) != template([]Route{{Host: "shop.apps.example.com", Path: "/"}}) {
		t.Fatal("adding an endpoint changed the pod template")
	}
}

func TestSystemVariablesFollowSettings(t *testing.T) {
	worker := app(func(a *App) { a.Spec.Port = 0 })
	names := map[string]bool{}
	for _, v := range SystemVariables(sysEnv, worker) {
		names[v.Name] = true
	}
	if names[SysPrivateDomain] || !names[SysAppName] {
		t.Fatalf("worker without networking or routes: %v", names)
	}
}

func TestOwnVariableOfASystemNameWins(t *testing.T) {
	a := app(func(a *App) { a.Spec.Variables = map[string]string{"E_APP_NAME": "legacy"} })
	p, err := EnvironmentBundle(sysEnv, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envValues(containerOf(t, decodeAll(t, p.Manifests), "Deployment/checkout"))["E_APP_NAME"]; ok {
		t.Fatal("the system value would shadow the app's own variable")
	}
}

func TestSystemNamesAreReserved(t *testing.T) {
	a := app(func(a *App) { a.Spec.Variables = map[string]string{"E_PROJECT_ID": "x"} })
	if err := a.Spec.Validate(nil); err == nil || !strings.Contains(err.Error(), "set automatically") {
		t.Fatalf("validate: %v", err)
	}
	if ValidSecretName("E_APP_ID") == nil {
		t.Fatal("secret named like a system variable")
	}
	if ValidSecretName("E_SOMETHING_ELSE") != nil {
		t.Fatal("only the exact names are reserved")
	}
}

func TestReferencingSystemVariables(t *testing.T) {
	api := app(func(a *App) {
		a.ID, a.Name = "app-api", "api"
		a.Spec.Routes = []Route{{Host: "api.apps.example.com", Path: "/"}}
	})
	web := app(func(a *App) {
		a.Spec.Variables = map[string]string{
			"API_HOST":     "${{ api.E_PRIVATE_DOMAIN }}",
			"API_INTERNAL": "http://${{ api.E_PRIVATE_DOMAIN }}:8080",
		}
	})
	p, err := EnvironmentBundle(sysEnv, []App{api, web}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(userEnv(containerOf(t, decodeAll(t, p.Manifests), "Deployment/checkout")))
	want := `[{"name":"API_HOST","value":"api.shop-staging.svc.cluster.local"},` +
		`{"name":"API_INTERNAL","value":"http://api.shop-staging.svc.cluster.local:8080"}]`
	if string(raw) != want {
		t.Fatalf("env:\n%s\nwant\n%s", raw, want)
	}

	// A worker has no private domain to reference.
	api.Spec.Port, api.Spec.Routes = 0, nil
	if _, err := EnvironmentBundle(sysEnv, []App{api, web}, "c1", 1); err == nil {
		t.Fatal("referenced a private domain the app doesn't have")
	}
}

func TestAnAppReferencesItsOwnNamespace(t *testing.T) {
	a := app(func(a *App) {
		a.Spec.Variables = map[string]string{"PEER": "rabbit@checkout-0.checkout-headless.${{ checkout.E_APP_NAMESPACE }}.svc.cluster.local"}
	})
	p, err := EnvironmentBundle(sysEnv, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := envValues(containerOf(t, decodeAll(t, p.Manifests), "Deployment/checkout"))["PEER"]; got != "rabbit@checkout-0.checkout-headless.shop-staging.svc.cluster.local" {
		t.Fatalf("PEER = %q", got)
	}
}

func TestOwnSystemVariablesInShortForm(t *testing.T) {
	if got := Qualify("rabbit@${{ E_APP_NAME }}-0.${{E_APP_NAME}}-headless.${{ E_APP_NAMESPACE }} ${{ E_NOPE }} ${{ other.E_APP_ID }}", "rabbitmq"); got !=
		"rabbit@${{ rabbitmq.E_APP_NAME }}-0.${{ rabbitmq.E_APP_NAME }}-headless.${{ rabbitmq.E_APP_NAMESPACE }} ${{ E_NOPE }} ${{ other.E_APP_ID }}" {
		t.Fatalf("qualified: %s", got)
	}
	a := app(func(a *App) {
		a.Spec.Variables = map[string]string{"NODES": "rabbit@${{ E_APP_NAME }}-0.${{ E_APP_NAME }}-headless.${{ E_APP_NAMESPACE }}.svc.cluster.local"}
	})
	p, err := EnvironmentBundle(sysEnv, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := envValues(containerOf(t, decodeAll(t, p.Manifests), "Deployment/checkout"))["NODES"]; got != "rabbit@checkout-0.checkout-headless.shop-staging.svc.cluster.local" {
		t.Fatalf("NODES = %q", got)
	}
}
