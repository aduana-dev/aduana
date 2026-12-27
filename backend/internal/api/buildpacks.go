package api

import (
	"context"
	"path"
	"strings"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// How a repo app's image is built.
const (
	builderDockerfile = "dockerfile"
	builderBuildpacks = render.BuilderBuildpacks
)

// minBuildpacksAgent is the first agent that builds with buildpacks. An older one would
// ignore the setting and look for a Dockerfile.
const minBuildpacksAgent = "0.17.0"

// staticSite is a site that a script builds and a web server serves, such as a Vite app.
// Without it, buildpacks would take the repo for a Node server.
type staticSite struct {
	Script string `json:"script"` // The package.json script that builds it; "build" when empty
	Output string `json:"output"` // The folder it writes, relative to the source folder; "dist" when empty
}

// builderOptions say how a repo app builds. Empty is a Dockerfile, for clients that don't
// know buildpacks.
type builderOptions struct {
	Builder    string      `json:"builder"`
	StaticSite *staticSite `json:"staticSite"` // Only for buildpacks
}

func (o *builderOptions) clean() error {
	switch o.Builder {
	case "", builderDockerfile:
		o.Builder, o.StaticSite = builderDockerfile, nil
		return nil
	case builderBuildpacks:
	default:
		return badRequest("choose Dockerfile or Buildpacks to build with")
	}
	if o.StaticSite == nil {
		return nil
	}
	st := *o.StaticSite
	if st.Script = strings.TrimSpace(st.Script); st.Script == "" {
		st.Script = "build"
	}
	if len(st.Script) > 200 || strings.ContainsAny(st.Script, ",\n\r") {
		return badRequest("enter the script as it's named in package.json, such as build")
	}
	out := strings.TrimPrefix(strings.TrimSpace(st.Output), "./")
	if out == "" {
		out = "dist"
	}
	clean := path.Clean(out)
	if strings.HasPrefix(out, "/") || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.ContainsAny(out, "\n\r") {
		return badRequest("enter the output folder relative to the source folder, such as dist")
	}
	st.Output = clean
	o.StaticSite = &st
	return nil
}

func (o builderOptions) buildpacks() bool { return o.Builder == builderBuildpacks }

// columns are the options as repo_links stores them.
func (o builderOptions) columns() (builder string, static bool, script, output string) {
	if o.StaticSite == nil {
		return o.Builder, false, "", ""
	}
	return o.Builder, true, o.StaticSite.Script, o.StaticSite.Output
}

func linkBuilder(builder string, static bool, script, output string) builderOptions {
	o := builderOptions{Builder: builder}
	if static {
		o.StaticSite = &staticSite{Script: script, Output: output}
	}
	return o
}

// env are the settings Paketo's web server buildpack reads. Unknown addresses serve
// index.html, since single-page apps handle them in the browser.
func (st staticSite) env() map[string]string {
	return map[string]string{
		"BP_NODE_RUN_SCRIPTS": st.Script, "BP_WEB_SERVER": "nginx", "BP_WEB_SERVER_ROOT": st.Output, "BP_WEB_SERVER_ENABLE_PUSH_STATE": "true",
	}
}

// cacheImage is where an app keeps its build cache: beside its image, under a tag of its
// own. Copies of an app, such as in PR environments, have another ID, so building a pull
// request can't change what production builds from.
func cacheImage(b store.Build) string {
	repo, _, err := imageRepo(b.Image)
	if err != nil {
		return ""
	}
	return repo + ":cache-" + b.AppID.String()
}

// useBuildpacks fills in a build that uses buildpacks, and returns the values to seal with
// it beside the Git token and the registry login.
func (s *Server) useBuildpacks(ctx context.Context, b store.Build, link store.RepoLink, opts builderOptions, p *agentv1.BuildPayload, registry []byte) (map[string][]byte, error) {
	cfg := s.cfg.Buildpacks
	p.Builder, p.Dockerfile, p.Target = builderBuildpacks, "", ""
	p.BuilderImage, p.BaseImage = s.pinImage(ctx, cfg.Builder), cfg.BaseImage
	if b.Kind == buildKindRebuild {
		p.BuilderImage = b.BuilderImage // The one it was queued for
	}
	for _, a := range cfg.Addons {
		p.AddonImages = append(p.AddonImages, s.pinImage(ctx, a))
	}
	p.CacheImage = cacheImage(b)

	values, env, err := s.packageFiles(ctx)
	if err != nil {
		return nil, err
	}
	if opts.StaticSite != nil {
		for k, v := range opts.StaticSite.env() {
			env[k] = v
		}
	}
	p.BuildEnv = env

	// The cluster downloads the builder and the add-ons with the logins of Image
	// Registries. The steps that push also read the base image, so they get its login too.
	pull, err := s.imageLogins(ctx, append([]string{cfg.Builder}, cfg.Addons...)...)
	if err != nil {
		return nil, err
	}
	if len(pull) > 0 {
		if values["pull_config"], err = withLogins(nil, pull); err != nil {
			return nil, err
		}
	}
	base := cfg.BaseImage
	if base == "" {
		base = cfg.Builder // The builder names a base image beside it
	}
	logins, err := s.imageLogins(ctx, base)
	if err != nil {
		return nil, err
	}
	if values["registry_config"], err = withLogins(registry, logins); err != nil {
		return nil, err
	}
	return values, s.q.SetBuildBuilder(ctx, store.SetBuildBuilderParams{ID: b.ID, Builder: builderBuildpacks, BuilderImage: p.BuilderImage, SettingsHash: buildSettings(link)})
}
