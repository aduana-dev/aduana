#!/usr/bin/env bash
# Installs pnpm, then the app's packages exactly as its lockfile says, development ones
# included: the build script, which runs next, needs them. prune.sh removes those afterwards.
set -euo pipefail

layers=$CNB_LAYERS_DIR
say() { echo "$1"; printf '%s' "$1" > /dev/termination-log; exit 1; }

# Where the app says which pnpm it uses, most exact first. The lockfile's format tells the
# older ones apart.
want=$(node -e '
const app = JSON.parse(require("fs").readFileSync("package.json", "utf8"));
const [, exact] = /^pnpm@([^+]+)/.exec(app.packageManager || "") || [];
const dev = [].concat(app.devEngines?.packageManager || []).find((m) => m.name === "pnpm");
console.log(exact || dev?.version || app.engines?.pnpm || "");')
if [ -z "$want" ]; then
  case "$(sed -n "/^lockfileVersion:/{s/[^0-9]*\([0-9]*\).*/\1/p;q;}" pnpm-lock.yaml)" in
    5) want=7 ;;
    6) want=8 ;;
    *) want=12 ;;
  esac
fi

# The layer isn't called "store": buildpacks keep store.toml for something else, and the
# cache would silently never come back.
mkdir -p "$layers/pnpm/env.build" "$layers/pnpm/env.launch" "$layers/downloads" "$layers/path/env.launch"
printf '[types]\ncache = true\n' > "$layers/downloads.toml"
# Packages of old lockfiles stay in the cache, so it starts over when it gets big.
if [ "$(du -sm "$layers/downloads" | cut -f 1)" -gt 2048 ]; then rm -rf "$layers/downloads/"*; fi

# These reach the steps that follow too, whose scripts can call pnpm.
set_env() { export "$1=$2"; printf '%s' "$2" > "$layers/pnpm/env.build/$1.override"; }
set_env CI true
for binding in "${CNB_PLATFORM_DIR:-/platform}"/bindings/*/; do
  if [ -f "$binding.npmrc" ] && [ "$(cat "$binding/type")" = npmrc ]; then set_env NPM_CONFIG_USERCONFIG "$binding.npmrc"; fi
done

echo "Installing pnpm $want"
# It works without its own install script, which newer versions of npm hold back.
npm install --global --ignore-scripts --no-audit --no-fund --no-update-notifier --prefix "$layers/pnpm" "pnpm@$want" ||
  say "pnpm $want couldn't be installed. Check the pnpm version in package.json."
export PATH="$layers/pnpm/bin:$PATH"
version=$(pnpm --version)
echo "Using pnpm $version"
# pnpm 11 renamed its variables, and npm warns about the old name.
if [ "${version%%.*}" -gt 10 ]; then name=PNPM_CONFIG_STORE_DIR; else name=npm_config_store_dir; fi
set_env "$name" "$layers/downloads/packages"

# pnpm is only in the image when the start script calls it. It would check the packages first,
# and find the development ones gone.
if node -e 'process.exit(/\bpnpm\b/.test(JSON.parse(require("fs").readFileSync("package.json", "utf8")).scripts?.start) ? 0 : 1)'; then
  printf '[types]\nbuild = true\nlaunch = true\n' > "$layers/pnpm.toml"
  printf false > "$layers/pnpm/env.launch/PNPM_CONFIG_VERIFY_DEPS_BEFORE_RUN.override"
else
  printf '[types]\nbuild = true\n' > "$layers/pnpm.toml"
fi

# The start script finds the packages' commands, as it does under pnpm.
printf '[types]\nlaunch = true\n' > "$layers/path.toml"
printf '%s' "$PWD/node_modules/.bin" > "$layers/path/env.launch/PATH.prepend"
printf ':' > "$layers/path/env.launch/PATH.delim"

# Buildpacks set NODE_ENV to production, which makes older versions skip development packages.
if ! pnpm install --frozen-lockfile --prod=false 2>&1 | tee /tmp/pnpm.log; then
  if grep -q ERR_PNPM_OUTDATED_LOCKFILE /tmp/pnpm.log; then
    say "pnpm-lock.yaml doesn't match package.json. Run pnpm install, and commit pnpm-lock.yaml."
  elif grep -q ERR_PNPM_IGNORED_BUILDS /tmp/pnpm.log; then
    say "A package has an install script that nobody approved. Run pnpm approve-builds, and commit pnpm-workspace.yaml."
  fi
  say "The packages couldn't be installed. The end of the build log shows pnpm's error."
fi
