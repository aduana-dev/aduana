#!/usr/bin/env bash
# Runs after the app's build script, and leaves out of the image what only that needed.
set -euo pipefail
if [ -n "${BP_WEB_SERVER:-}" ]; then
  rm -rf node_modules # A web server serves the files the build script wrote.
else
  pnpm prune --prod --ignore-scripts
fi
