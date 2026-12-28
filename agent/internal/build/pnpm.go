package build

import _ "embed"

// Paketo has no buildpack for pnpm: its npm one would ignore the lockfile and install other
// versions. So the agent brings its own, as files it writes into the build, with no image to
// publish. Everything else is still Paketo's, from Node to the web server of a static site.
//
// The builder names npm-install inside buildpacks that only list others, such as nodejs. For
// a repo with a pnpm lockfile, pnpmScript links to all of the builder's buildpacks and edits
// a copy of those lists: ours takes npm-install's place, and removes development packages
// once the app's build script ran. The builder decides everything else as it always does.

var (
	//go:embed pnpm/detect.sh
	pnpmDetect string
	//go:embed pnpm/install.sh
	pnpmInstall string
	//go:embed pnpm/prune.sh
	pnpmPrune string
)

// pnpmBuildpacks is the folder that detect and build use instead of the builder's.
const pnpmBuildpacks = "/extras/pnpm"

// pnpmScript is the part of the prepare script for pnpm. It starts in the app's folder.
var pnpmScript = `workspace="This app is part of a pnpm workspace, which can't be built without a Dockerfile yet. Add a Dockerfile, and choose Dockerfile under Build with."
if [ -f pnpm-lock.yaml ]; then
  # The file also holds settings, so an app on its own can have one.
  if [ -f pnpm-workspace.yaml ] && awk '
    /^packages:/ { list = 1; if ($0 ~ /\[.*[A-Za-z0-9*]/) many = 1; next }
    /^[^ #-]/ { list = 0 }
    list && /^ *-/ { gsub(/^ *- *|["\047]| *(#.*)?$/, ""); if ($0 != "." && $0 !~ /^!/) many = 1 }
    END { exit !many }' pnpm-workspace.yaml; then say "$workspace"; fi
  ours() { # name, its build script
    mkdir -p "` + pnpmBuildpacks + `/aduana_$1/1/bin"
    printf 'api = "0.10"\n[buildpack]\nid = "aduana/%s"\nversion = "1"\nname = "aduana %s"\n' "$1" "$1" > "` + pnpmBuildpacks + `/aduana_$1/1/buildpack.toml"
    cat > "` + pnpmBuildpacks + `/aduana_$1/1/bin/build"
    chmod +x "` + pnpmBuildpacks + `/aduana_$1/1/bin/build"
  }
  ours pnpm <<'ADUANA_EOF'
` + pnpmInstall + `ADUANA_EOF
  ours pnpm-prune <<'ADUANA_EOF'
` + pnpmPrune + `ADUANA_EOF
  cat > ` + pnpmBuildpacks + `/aduana_pnpm/1/bin/detect <<'ADUANA_EOF'
` + pnpmDetect + `ADUANA_EOF
  printf '#!/bin/sh\n[ -f pnpm-lock.yaml ] || exit 100\n' > ` + pnpmBuildpacks + `/aduana_pnpm-prune/1/bin/detect
  chmod +x ` + pnpmBuildpacks + `/aduana_*/1/bin/detect
  found=
  for dir in /cnb/buildpacks/*/*; do
    to="` + pnpmBuildpacks + `/$(basename "$(dirname "$dir")")"
    mkdir -p "$to"
    if ! grep -q '^\[\[order\]\]' "$dir/buildpack.toml" || ! grep -q '"paketo-buildpacks/npm-install"' "$dir/buildpack.toml"; then
      ln -s "$dir" "$to/"
      continue
    fi
    found=1
    to="$to/$(basename "$dir")"
    mkdir "$to"
    awk '
      function prune() { if (due) print "\n  [[order.group]]\n    id = \"aduana/pnpm-prune\"\n    version = \"1\"\n"; due = 0 }
      /^ *\[/ { if (script || $0 ~ /\[\[order\]\]/) prune(); npm = script = 0 }
      /^ *id *= *"paketo-buildpacks\/npm-install"/ { npm = due = 1; sub(/paketo-buildpacks\/npm-install/, "aduana/pnpm") }
      /^ *id *= *"paketo-buildpacks\/node-run-script"/ { script = 1 }
      npm && /^ *version *=/ { sub(/".*"/, "\"1\"") }
      { print }
      END { prune() }' "$dir/buildpack.toml" > "$to/buildpack.toml"
  done
  [ -n "$found" ] || say "This app uses pnpm, which can't be built without a Dockerfile here. Add a Dockerfile, and choose Dockerfile under Build with."
elif [ -f package.json ] && [ ! -f package-lock.json ] && [ ! -f yarn.lock ]; then
  # The lockfile of a workspace is in a folder above, where nothing would look for it.
  up=$app
  while [ "$up" != /workspace ]; do
    up=$(dirname "$up")
    if [ -f "$up/pnpm-lock.yaml" ] && [ -f "$up/pnpm-workspace.yaml" ]; then say "$workspace"; fi
  done
fi
`
