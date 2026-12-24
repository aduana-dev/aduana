#!/bin/sh
# Lints and renders the Helm chart with each file in its ci/ directory, and checks that it
# neither accepts secret values nor renders a Secret, and that its network policies are on.
# Then runs the suites in its tests/ directory with helm-unittest.
set -eu

chart=charts/aduana
values=$chart/ci/default-values.yaml

for f in "$chart"/ci/*.yaml; do
  helm lint --strict "$chart" -f "$f"
  out=$(helm template aduana "$chart" -f "$f")
  if printf '%s\n' "$out" | grep -q '^kind: Secret$'; then
    echo "$f: the chart renders a Secret" >&2; exit 1
  fi
done

count=$(helm template aduana "$chart" -f "$values" | grep -c '^kind: NetworkPolicy$' || true)
[ "$count" = 3 ] || { echo "expected a NetworkPolicy for web, backend and trivy, got $count" >&2; exit 1; }

mirrors=$(helm template aduana "$chart" -f "$values" --set networkPolicy=null \
  --set 'config.scanning.trivyDbRepository=ghcr.io/a/b:2\,reg.local:5000/db:2')
printf '%s\n' "$mirrors" | grep -q 'port: 5000$' ||
  { echo "Trivy can't reach a second database mirror's port" >&2; exit 1; }

# Behind an Ingress, the audit log must record the person's address, not the controller's.
helm template aduana "$chart" -f "$values" --set ingress.enabled=true |
  grep -A1 'name: ADUANA_TRUSTED_PROXY_COUNT' | grep -q 'value: "2"' ||
  { echo "the chart doesn't count the Ingress as a proxy" >&2; exit 1; }

# refuses <text the error must have> <helm arguments...>
refuses() {
  want=$1; shift
  if out=$(helm template aduana "$chart" -f "$values" "$@" 2>&1); then
    echo "the chart accepted: $*" >&2; exit 1
  fi
  case $out in
    *do-not-print*) echo "the error prints the secret: $*" >&2; exit 1 ;;
    *"$want"*) ;;
    *) printf 'unexpected error for %s:\n%s\n' "$*" "$out" >&2; exit 1 ;;
  esac
}

refuses "secrets.existingSecret is required" --set secrets.existingSecret=
for key in masterKey databaseUrl migrateDatabaseUrl oidcClientSecret agentPullSecret trivyServerToken; do
  refuses "secrets.$key isn't supported" --set "secrets.$key=do-not-print"
done
echo "The chart takes no secret values, and its network policies are on"

# helm-unittest runs as its own program, not as a Helm plugin, so it works with any Helm.
# It's downloaded to bin/ once. To upgrade it, change the version and the checksums, which
# are in helm-unittest-checksum.sha on its release page.
version=1.3.0
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) platform=linux-amd64 sum=086174ce86e866266a70d1144764a8eac7dc04b9825141df09df0900773b040a ;;
  Linux-aarch64 | Linux-arm64) platform=linux-arm64 sum=166bb056a03bd3d06bd7621157c01a3d386b17461a0a0f776311fe2670346e52 ;;
  Darwin-x86_64) platform=macos-amd64 sum=e2d5c73ee7d09b26676ea4470777ee2aeaa59d12600551a20fef14a1a5d8de08 ;;
  Darwin-arm64) platform=macos-arm64 sum=8935d30523bcfe29775ea0a42aa2a3947cc409a5a9037a92b2aaaa2430bfd5c4 ;;
  *) echo "helm-unittest has no build for $(uname -sm)" >&2; exit 1 ;;
esac

unittest=bin/helm-unittest-$version
if [ ! -x "$unittest" ]; then
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  curl -fsSL --retry 3 -o "$tmp/archive.tgz" \
    "https://github.com/helm-unittest/helm-unittest/releases/download/v$version/helm-unittest-$platform-$version.tgz"
  if command -v sha256sum > /dev/null; then sha="sha256sum"; else sha="shasum -a 256"; fi
  echo "$sum  $tmp/archive.tgz" | $sha -c - > /dev/null
  tar -xzf "$tmp/archive.tgz" -C "$tmp" "untt-$platform"
  mkdir -p bin
  mv "$tmp/untt-$platform" "$unittest"
fi
"$unittest" --strict "$chart"
