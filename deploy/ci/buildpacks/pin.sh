#!/bin/sh
# Moves the pins of the public builder and of the Rust add-on, in the backend's defaults, the
# chart's values and the chart's test. The Buildpacks workflow runs it every week, and opens
# a pull request with what changed.
#
# It needs curl and jq.
#
#   sh deploy/ci/buildpacks/pin.sh                    to what each one's latest tag names now
#   sh deploy/ci/buildpacks/pin.sh latest             only prints those, and changes nothing
#   sh deploy/ci/buildpacks/pin.sh <builder> <rust>   to these, each as repo:version@sha256:digest
set -eu

cd "$(dirname "$0")/../../.."

builder=paketobuildpacks/ubuntu-noble-builder
rust=paketocommunity/rust

# newest <repo>: the image that the latest tag names, by its version and digest.
newest() {
  curl -fsSL --retry 3 "https://hub.docker.com/v2/repositories/$1/tags?page_size=100&ordering=last_updated" |
    jq -er --arg repo "$1" '
      (.results[] | select(.name == "latest") | .digest) as $latest
      | first(.results[] | select(.digest == $latest and (.name | test("^[0-9]+\\.[0-9]+\\.[0-9]+$"))))
      | "\($repo):\(.name)@\(.digest)"'
}

# pin <repo> <image>: writes the image wherever the repo is pinned.
pin() {
  echo "$2" | grep -Eq "^$1:[0-9]+\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}\$" || { echo "not a pin of $1: $2" >&2; exit 1; }
  for file in backend/internal/config/config.go charts/aduana/values.yaml charts/aduana/tests/buildpacks_test.yaml; do
    grep -q "$1:[0-9.]*@sha256:" "$file" || { echo "$file doesn't pin $1" >&2; exit 1; }
    sed -E "s#$1:[0-9.]+@sha256:[0-9a-f]{64}#$2#g" "$file" > "$file.new"
    cat "$file.new" > "$file"
    rm "$file.new"
  done
}

case "${1:-}" in
  latest | "") new_builder=$(newest $builder) new_rust=$(newest $rust) ;;
  *) new_builder=$1 new_rust=${2:?give the Rust add-on too} ;;
esac
if [ "${1:-}" = latest ]; then
  printf 'builder=%s\nrust=%s\n' "$new_builder" "$new_rust"
  exit
fi
pin $builder "$new_builder"
pin $rust "$new_rust"
printf '%s\n%s\n' "$new_builder" "$new_rust"
