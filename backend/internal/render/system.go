package render

import (
	"fmt"
	"strconv"
	"strings"
)

// SystemPrefix starts the name of every variable the platform sets on an app by itself.
const SystemPrefix = "E_"

// ClusterDomain is the cluster DNS suffix private domains are built on.
const ClusterDomain = "cluster.local"

// SystemVariable is one variable the platform sets on every instance of an app, from
// what it already knows about the app. People can read and reference it, not change it.
type SystemVariable struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	Description string `json:"description"`
}

// System variable names.
const (
	SysPrivateDomain   = SystemPrefix + "PRIVATE_DOMAIN"
	SysProjectName     = SystemPrefix + "PROJECT_NAME"
	SysProjectID       = SystemPrefix + "PROJECT_ID"
	SysEnvironmentName = SystemPrefix + "ENVIRONMENT_NAME"
	SysEnvironmentID   = SystemPrefix + "ENVIRONMENT_ID"
	SysAppName         = SystemPrefix + "APP_NAME"
	SysAppID           = SystemPrefix + "APP_ID"
	SysAppNamespace    = SystemPrefix + "APP_NAMESPACE"
)

var systemNames = map[string]bool{
	SysPrivateDomain: true, SysProjectName: true, SysProjectID: true,
	SysEnvironmentName: true, SysEnvironmentID: true, SysAppName: true, SysAppID: true, SysAppNamespace: true,
}

// IsSystemVariable reports whether the platform sets a variable of this name.
func IsSystemVariable(name string) bool { return systemNames[name] }

func reservedName(name string) error {
	if IsSystemVariable(name) {
		return fmt.Errorf("%s is set automatically. Pick another name", name)
	}
	return nil
}

// PrivateDomain is the name other apps in the cluster reach the app's Service by.
func PrivateDomain(app, namespace string) string {
	return app + "." + namespace + ".svc." + ClusterDomain
}

// SystemVariables lists what the platform sets on app a in Environment e, in a fixed order.
// Variables that only make sense with networking are left out without it.
func SystemVariables(e Environment, a App) []SystemVariable {
	var out []SystemVariable
	if a.Spec.Networking() {
		out = append(out, SystemVariable{SysPrivateDomain, PrivateDomain(a.Name, e.Namespace), "The private DNS name other apps in the cluster reach this app by."})
	}
	return append(out,
		SystemVariable{SysProjectName, e.ProjectName, "The name of the project the app belongs to."},
		SystemVariable{SysProjectID, e.ProjectID, "The ID of the project the app belongs to."},
		SystemVariable{SysEnvironmentName, e.Name, "The name of the app's environment."},
		SystemVariable{SysEnvironmentID, e.ID, "The ID of the app's environment."},
		SystemVariable{SysAppName, a.Name, "The app's name."},
		SystemVariable{SysAppID, a.ID, "The app's ID."},
		SystemVariable{SysAppNamespace, e.Namespace, "The Kubernetes namespace the app runs in, for building cluster DNS names such as an instance's: <app>-0.<app>-headless.<namespace>.svc.cluster.local."},
	)
}

// systemValue is the value of one system variable of a, if the platform sets it there.
// A variable or secret of the same name, kept from before the name was reserved, wins.
func systemValue(e Environment, a App, name string) (string, bool) {
	if !IsSystemVariable(name) || a.definesOwn(name) {
		return "", false
	}
	for _, v := range SystemVariables(e, a) {
		if v.Name == name {
			return v.Value, true
		}
	}
	return "", false
}

// portEnv tells an app built with buildpacks which port to listen on: what they start by
// default reads PORT. The app's own PORT wins.
func portEnv(a App) []obj {
	if a.Spec.ImageBuilder != BuilderBuildpacks || !a.Spec.Networking() || a.definesOwn("PORT") {
		return nil
	}
	return []obj{{"name": "PORT", "value": strconv.Itoa(int(a.Spec.Port))}}
}

func (a App) definesOwn(name string) bool {
	if _, ok := a.Spec.Variables[name]; ok {
		return true
	}
	for _, s := range a.Secrets {
		if s.Name == name {
			return true
		}
	}
	return false
}

// systemEnv is the container env entries of the system variables. None comes from the
// app's external endpoints, so adding or changing one never restarts the app: people put
// public URLs in variables themselves.
func systemEnv(e Environment, a App) []obj {
	var out []obj
	for _, v := range SystemVariables(e, a) {
		if a.definesOwn(v.Name) {
			continue
		}
		out = append(out, obj{"name": v.Name, "value": escapeExpansion(v.Value)})
	}
	return out
}

// escapeExpansion keeps Kubernetes from expanding $(VAR) in a literal value.
func escapeExpansion(v string) string { return strings.ReplaceAll(v, "$(", "$$(") }
