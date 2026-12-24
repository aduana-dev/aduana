#!/bin/sh
# Lints and renders the Helm chart with each file in its ci/ directory, and checks that it
# neither accepts secret values nor renders a Secret, and that its network policies are on.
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
