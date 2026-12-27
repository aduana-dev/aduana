package render

// BuilderBuildpacks marks an image that aduana built with Cloud Native Buildpacks.
const BuilderBuildpacks = "buildpacks"

// launcher starts a program in an image built with buildpacks, after setting up the runtime
// it needs: the languages aren't on the image's PATH.
const launcher = "/cnb/lifecycle/launcher"

// launch is a command as the container must run it. Kubernetes replaces the image's
// entrypoint with a command, and an image built with buildpacks can't start without its
// launcher. The -- passes the arguments as they are, without a shell.
func (s *AppSpec) launch(command []string) []string {
	if s.ImageBuilder != BuilderBuildpacks || len(command) == 0 {
		return command
	}
	return append([]string{launcher, "--"}, command...)
}
