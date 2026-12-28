#!/usr/bin/env bash
# Takes the place of Paketo's npm-install, so it offers what that offers. It asks for
# node_modules itself too: an app may be started by a command aduana sets, which no buildpack
# knows about. Like npm-install, it's what passes on the Node version package.json asks for;
# Node's own buildpack only reads .nvmrc and .node-version.
set -eu
[ -f pnpm-lock.yaml ] && [ -f package.json ] || exit 100
cat > "$CNB_BUILD_PLAN_PATH" <<PLAN
[[provides]]
name = "node_modules"
[[requires]]
name = "node_modules"
[[requires]]
name = "node"
[requires.metadata]
build = true
launch = true
$(jq -r '.engines.node // empty | "version = \(tojson)\nversion-source = \"package.json\""' package.json)
[[requires]]
name = "npm"
[requires.metadata]
build = true
PLAN
