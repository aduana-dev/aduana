#!/usr/bin/env bash
# Tries out aduana on your own machine, in two microsandbox microVMs:
#
#   aduana-platform  k3s with aduana, PostgreSQL, ClickHouse and Dex (sign-in)
#   aduana-apps      k3s with Envoy Gateway, cert-manager and the aduana agent
#
#   curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- --version 0.12.1
#
# Everything runs inside the microVMs: nothing is installed on the host, and `uninstall`
# removes it all. For evaluation only. Docs: https://docs.aduana.dev/operator/deployment/quick-install/
set -euo pipefail

PLATFORM=aduana-platform
APPS=aduana-apps
CLUSTER_NAME=quick-install

K3S_IMAGE=rancher/k3s:v1.35.12-k3s1
ENVOY_GATEWAY_VERSION=v1.10.0
CERT_MANAGER_VERSION=v1.21.3
POSTGRES_IMAGE=postgres:18-alpine
CLICKHOUSE_IMAGE=clickhouse/clickhouse-server:26.8-distroless
DEX_IMAGE=ghcr.io/dexidp/dex:v2.46.1
K9S_VERSION=v0.60.0
K9S_SHA256_ARM64=02f77292730706f30448a7ed30024558505b889a8d04d0a33fbb89ee9a1d3acc
K9S_SHA256_AMD64=5a85507b091a02d5891c90c2265d94f3ceb87b37bd9104f463fb919e7d71c53d

# The oldest release whose API this script speaks.
MIN_VERSION=0.12.0

# Names that resolve to 127.0.0.1 in public DNS.
LOOPBACK_DOMAIN=127-0-0-1.sslip.io
APPS_DOMAIN="apps.$LOOPBACK_DOMAIN"
DEX_HOST="dex.$LOOPBACK_DOMAIN"
# The host, as the microVMs see it.
HOST_ALIAS=host.microsandbox.internal

VERSION=""
# Where releases are published: the chart, and the images it runs.
REGISTRY=ghcr.io/aduana-dev
UI_PORT=9080
DEX_PORT=9556
CLICKHOUSE_PORT=9123
GATEWAY_PORT=""
CPUS=4
MEMORY=4G
DISK=30G
TMP=""

usage() {
  cat <<EOF
Usage: quick-install.sh [command] [options]

Commands:
  install      Create both microVMs and connect them (default)
  start        Start them again, after a stop or a reboot
  stop         Stop them and keep their data
  uninstall    Remove them and all their data

Options for install:
  --version <version>        aduana release to install, such as 0.12.0 (default: the latest)
  --registry <registry>      Where its chart and images are published (default: $REGISTRY)
  --ui-port <port>           Port for aduana (default: $UI_PORT)
  --dex-port <port>          Port for the sign-in page (default: $DEX_PORT)
  --clickhouse-port <port>   Port for ClickHouse (default: $CLICKHOUSE_PORT)
  --gateway-port <port>      Port for your apps (default: 443, or 8443 where 443 needs root)
  --cpus <n>                 CPUs of each microVM (default: $CPUS)
  --memory <size>            Memory of each microVM (default: $MEMORY)
  -h, --help                 Show this help
EOF
}

say() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# in_vm <vm> <command...>: no stdin, which holds this script under `curl | bash`.
in_vm() { local vm=$1; shift; msb exec "$vm" --no-stdin -q -- "$@"; }
k() { local vm=$1; shift; in_vm "$vm" kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml "$@"; }
# apply <vm>: applies the manifest on stdin.
apply() { msb exec "$1" --stream -q -- kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml apply -f - >/dev/null; }

# retry <seconds> <command...>: until it succeeds.
retry() {
  local deadline=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep 2
  done
}

vm_exists() { msb inspect "$1" >/dev/null 2>&1; }
hex() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }
port_in_use() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# at_least <a> <b>: a >= b, for plain x.y.z versions.
at_least() { [ "$(printf '%s\n%s\n' "$1" "$2" | sort -t. -k1,1n -k2,2n -k3,3n | head -1)" = "$2" ]; }

require_msb() {
  command -v curl >/dev/null || die "curl is required"
  command -v msb >/dev/null || die "microsandbox is required. Install it from https://microsandbox.dev, then run this again:
  curl -fsSL https://install.microsandbox.dev | sh"
}

# --- Release ----------------------------------------------------------------------------

chart_versions() { # <registry>
  local host=${1%%/*} path="${1#*/}/charts/aduana" token
  token=$(curl -fsS -m 20 "https://$host/token?scope=repository:$path:pull" | sed -nE 's/.*"token":"([^"]+)".*/\1/p') || return 1
  curl -fsS -m 20 -H "Authorization: Bearer $token" "https://$host/v2/$path/tags/list?n=1000" |
    tr ',[]' '\n' | sed -nE 's/^"([0-9]+\.[0-9]+\.[0-9]+)"$/\1/p' | sort -t. -k1,1n -k2,2n -k3,3n
}

resolve_release() {
  local found
  VERSION=${VERSION#v}
  if [ -n "$VERSION" ]; then
    [[ $VERSION =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "--version must look like 0.12.0, got \"$VERSION\""
  fi
  found=$(chart_versions "$REGISTRY" 2>/dev/null) || found=""
  [ -n "$found" ] || die "can't list aduana's releases at $REGISTRY/charts/aduana. Check your connection, and that the package is public"
  [ -n "$VERSION" ] || VERSION=$(printf '%s\n' "$found" | tail -1)
  at_least "$VERSION" "$MIN_VERSION" || die "quick install needs aduana $MIN_VERSION or later"
  printf '%s\n' "$found" | grep -qxF "$VERSION" || die "aduana $VERSION isn't published at $REGISTRY"
}

# --- MicroVMs ---------------------------------------------------------------------------

# Port 443 keeps the links aduana shows for apps working, as they carry no port.
choose_gateway_port() {
  [ -z "$GATEWAY_PORT" ] || return 0
  GATEWAY_PORT=443
  local first=0
  if [ "$(uname -s)" = Linux ] && [ "$(id -u)" != 0 ]; then
    first=$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start 2>/dev/null || echo 1024)
  fi
  if [ "$first" -gt 443 ] || port_in_use 443; then GATEWAY_PORT=8443; fi
}

# create_vm <name> <port mapping...>
create_vm() {
  local vm=$1 args=() p; shift
  for p in "$@"; do args+=(-p "$p"); done
  # Only the host itself gets in, whatever address a port is bound to. The microVM trusts
  # the CAs the host trusts, or downloads fail behind a proxy that inspects TLS.
  # KUBECONFIG is for k9s: k3s's own kubectl finds the file by itself.
  msb create "$K3S_IMAGE" --name "$vm" -q -e KUBECONFIG=/etc/rancher/k3s/k3s.yaml -c "$CPUS" -m "$MEMORY" --root-disk "flat:$DISK" \
    --net-rule allow@public --net-rule allow@dns --net-rule allow@host \
    --net-default-ingress deny --net-rule allow:ingress@127.0.0.0/8 --trust-host-cas \
    "${args[@]}" </dev/null >/dev/null
  msb exec "$vm" --stream -q -- sh -c 'mkdir -p /usr/local/bin && cat > /usr/local/bin/start-k3s' <<'EOF'
#!/bin/sh
# Runs k3s in a microVM, which boots without an init system.
mkdir -p /var/log
[ -s /etc/machine-id ] || tr -d - </proc/sys/kernel/random/uuid >/etc/machine-id
mount --make-rshared /

# microsandbox's kernel lacks three iptables extensions, and one unknown rule makes
# iptables-restore reject the whole set. Without this, NetworkPolicies aren't enforced and
# Services with several pods don't work. Dropped are the logging of refused packets
# (NFLOG), a second match for bridged packets that the plain rule already covers
# (physdev), and the random choice between a Service's pods (statistic): the first gets
# the traffic.
# It goes in /usr/local/bin, first in PATH: k3s replaces the names in /bin/aux itself.
cat > /usr/local/bin/iptables-restore <<'X'
#!/bin/sh
sed -E -e '/-j NFLOG|-m physdev/d' -e 's/-m statistic --mode random --probability [0-9.]+ //' |
  exec /bin/aux/iptables-nft-restore "$@"
X
chmod +x /usr/local/bin/iptables-restore

exec k3s server --disable traefik >>/var/log/k3s.log 2>&1
EOF
}

boot_k3s() { # <vm>
  msb exec "$1" -d -q -- sh /usr/local/bin/start-k3s </dev/null >/dev/null
}

# k9s, to look around each cluster. The microVM checks it, as hosts differ in sha256 tools.
install_k9s() {
  local arch=amd64 sum=$K9S_SHA256_AMD64 vm
  case $(uname -m) in arm64 | aarch64) arch=arm64 sum=$K9S_SHA256_ARM64 ;; esac
  curl -fsSL -m 300 -o "$TMP/k9s.tar.gz" \
    "https://github.com/derailed/k9s/releases/download/$K9S_VERSION/k9s_Linux_$arch.tar.gz" || return 1
  for vm in "$PLATFORM" "$APPS"; do
    msb exec "$vm" --stream -q -- sh -c "cat > /tmp/k9s.tar.gz && echo '$sum  /tmp/k9s.tar.gz' | sha256sum -c - &&
      tar -xzf /tmp/k9s.tar.gz -C /usr/local/bin k9s && rm /tmp/k9s.tar.gz" <"$TMP/k9s.tar.gz" >/dev/null || return 1
  done
}

# Helm runs in a pod, which has a CA bundle of its own: give it the microVM's.
share_cas() { # <vm>
  in_vm "$1" sh -c 'kubectl -n kube-system create configmap host-cas \
    --from-file=ca-bundle.crt=/etc/ssl/certs/ca-certificates.crt' >/dev/null
}

# --- Platform cluster -------------------------------------------------------------------

install_platform() {
  local owner_pw app_pw pg_pw oidc_secret master_key
  owner_pw=$(hex 16) app_pw=$(hex 16) pg_pw=$(hex 16) oidc_secret=$(hex 16)
  master_key=$(head -c 32 /dev/urandom | base64 | tr -d '\n')
  # bcrypt of "admin" and "user".
  # shellcheck disable=SC2016
  local admin_hash='$2a$10$KqUU8QvWwyhBSh6tvSAZOeiOEL/tuJ15IECKd1WQ5v9f9WdpcpiLG'
  # shellcheck disable=SC2016
  local user_hash='$2a$10$SmGOQkZmKrvIe.gCMcDxdeajHwF7HLrAj8qPSxWG59WglFjUkXMjy'

  apply "$PLATFORM" <<EOF
apiVersion: v1
kind: Namespace
metadata: {name: aduana}
---
# Pods reach Dex by the same address as the browser, so the OIDC issuer matches.
apiVersion: v1
kind: ConfigMap
metadata: {name: coredns-custom, namespace: kube-system}
data:
  dex.override: |
    rewrite name exact $DEX_HOST dex.aduana.svc.cluster.local
---
apiVersion: v1
kind: Secret
metadata: {name: postgres, namespace: aduana}
stringData:
  password: $pg_pw
  init.sql: |
    CREATE ROLE aduana_owner LOGIN PASSWORD '$owner_pw';
    CREATE ROLE aduana_app LOGIN PASSWORD '$app_pw';
    CREATE DATABASE aduana OWNER aduana_owner;
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: postgres, namespace: aduana}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 5Gi}}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: postgres, namespace: aduana}
spec:
  strategy: {type: Recreate}
  selector: {matchLabels: {app: postgres}}
  template:
    metadata: {labels: {app: postgres}}
    spec:
      containers:
        - name: postgres
          image: $POSTGRES_IMAGE
          env:
            - {name: POSTGRES_PASSWORD, valueFrom: {secretKeyRef: {name: postgres, key: password}}}
          ports: [{containerPort: 5432}]
          # Over TCP, so it fails while the image runs the init script on a socket only.
          readinessProbe: {exec: {command: [pg_isready, -h, 127.0.0.1, -U, postgres]}, periodSeconds: 2}
          volumeMounts:
            - {name: data, mountPath: /var/lib/postgresql}
            - {name: init, mountPath: /docker-entrypoint-initdb.d}
      volumes:
        - {name: data, persistentVolumeClaim: {claimName: postgres}}
        - {name: init, secret: {secretName: postgres, items: [{key: init.sql, path: init.sql}]}}
---
apiVersion: v1
kind: Service
metadata: {name: postgres, namespace: aduana}
spec: {selector: {app: postgres}, ports: [{port: 5432}]}
---
apiVersion: v1
kind: Secret
metadata: {name: clickhouse, namespace: aduana}
stringData: {password: $CLICKHOUSE_PW}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: clickhouse, namespace: aduana}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: clickhouse, namespace: aduana}
spec:
  strategy: {type: Recreate}
  selector: {matchLabels: {app: clickhouse}}
  template:
    metadata: {labels: {app: clickhouse}}
    spec:
      containers:
        - name: clickhouse
          image: $CLICKHOUSE_IMAGE
          env:
            - {name: CLICKHOUSE_USER, value: aduana}
            - {name: CLICKHOUSE_PASSWORD, valueFrom: {secretKeyRef: {name: clickhouse, key: password}}}
            - {name: CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT, value: "1"}
          ports: [{containerPort: 8123}]
          readinessProbe: {httpGet: {path: /ping, port: 8123}, periodSeconds: 2}
          resources: {limits: {memory: 1536Mi}}
          volumeMounts: [{name: data, mountPath: /var/lib/clickhouse}]
      volumes:
        - {name: data, persistentVolumeClaim: {claimName: clickhouse}}
---
apiVersion: v1
kind: Service
metadata: {name: clickhouse, namespace: aduana}
spec: {type: LoadBalancer, selector: {app: clickhouse}, ports: [{port: 8123}]}
---
apiVersion: v1
kind: Secret
metadata: {name: dex, namespace: aduana}
stringData:
  config.yaml: |
    issuer: http://$DEX_HOST:$DEX_PORT/dex
    storage: {type: memory}
    web: {http: 0.0.0.0:5556}
    oauth2: {skipApprovalScreen: true}
    staticClients:
      - id: aduana
        name: aduana
        secret: $oidc_secret
        redirectURIs: ["http://localhost:$UI_PORT/api/v1/auth/oidc/callback"]
    enablePasswordDB: true
    staticPasswords:
      - {email: admin, username: admin, name: Admin, hash: "$admin_hash", userID: admin, groups: [admins]}
      - {email: user, username: user, name: User, hash: "$user_hash", userID: user, groups: [users]}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: dex, namespace: aduana}
spec:
  selector: {matchLabels: {app: dex}}
  template:
    metadata: {labels: {app: dex}}
    spec:
      containers:
        - name: dex
          image: $DEX_IMAGE
          args: [dex, serve, /config/config.yaml]
          ports: [{containerPort: 5556}]
          readinessProbe: {httpGet: {path: /dex/healthz, port: 5556}, periodSeconds: 2}
          volumeMounts: [{name: config, mountPath: /config}]
      volumes: [{name: config, secret: {secretName: dex}}]
---
apiVersion: v1
kind: Service
metadata: {name: dex, namespace: aduana}
spec: {type: LoadBalancer, selector: {app: dex}, ports: [{port: $DEX_PORT, targetPort: 5556}]}
---
apiVersion: helm.cattle.io/v1
kind: HelmChart
metadata: {name: aduana, namespace: kube-system}
spec:
  chart: oci://$REGISTRY/charts/aduana
  repoCAConfigMap: {name: host-cas}
  version: $VERSION
  targetNamespace: aduana
  valuesContent: |
    publicUrl: http://localhost:$UI_PORT
    imageRegistry: $REGISTRY
    secrets:
      masterKey: $master_key
      databaseUrl: postgres://aduana_app:$app_pw@postgres:5432/aduana
      migrateDatabaseUrl: postgres://aduana_owner:$owner_pw@postgres:5432/aduana
      oidcClientSecret: $oidc_secret
    config:
      oidc: {issuer: "http://$DEX_HOST:$DEX_PORT/dex", clientId: aduana}
      roleGroups: {admin: admins, user: users}
    agent: {url: "http://$HOST_ALIAS:$UI_PORT"}
    web:
      replicaCount: 1
      service: {type: LoadBalancer}
EOF
}

# --- Apps cluster -----------------------------------------------------------------------

install_apps_prerequisites() {
  apply "$APPS" <<EOF
apiVersion: helm.cattle.io/v1
kind: HelmChart
metadata: {name: envoy-gateway, namespace: kube-system}
spec:
  chart: oci://docker.io/envoyproxy/gateway-helm
  repoCAConfigMap: {name: host-cas}
  version: $ENVOY_GATEWAY_VERSION
  targetNamespace: envoy-gateway-system
  createNamespace: true
---
apiVersion: helm.cattle.io/v1
kind: HelmChart
metadata: {name: cert-manager, namespace: kube-system}
spec:
  chart: oci://quay.io/jetstack/charts/cert-manager
  repoCAConfigMap: {name: host-cas}
  version: $CERT_MANAGER_VERSION
  targetNamespace: cert-manager
  createNamespace: true
  valuesContent: |
    crds: {enabled: true}
    config: {enableGatewayAPI: true}
EOF
}

apply_gateway_class() {
  apply "$APPS" <<'EOF'
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata: {name: aduana}
spec: {controllerName: gateway.envoyproxy.io/gatewayclass-controller}
---
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata: {name: aduana}
spec: {selfSigned: {}}
EOF
}

# --- Connecting them --------------------------------------------------------------------

# Resolved here rather than by DNS, as some routers drop answers that point at 127.0.0.1.
web() { curl -sS -m 20 --noproxy '*' --resolve "$DEX_HOST:$DEX_PORT:127.0.0.1" -b "$TMP/cookies" -c "$TMP/cookies" "$@"; }

# api <method> <path> [body file]
api() {
  local args=(-X "$1" -H "X-CSRF-Token: $CSRF" -w '\n%{http_code}') out code
  [ $# -lt 3 ] || args+=(-H 'Content-Type: application/json' --data-binary "@$3")
  out=$(web "${args[@]}" "http://localhost:$UI_PORT/api/v1$2") || return 1
  code=${out##*$'\n'}
  printf '%s' "${out%$'\n'*}"
  case $code in 2*) ;; *) return 1 ;; esac
}

sign_in() {
  local form
  rm -f "$TMP/cookies"
  form=$(web -L -o "$TMP/login.html" -w '%{url_effective}' "http://localhost:$UI_PORT/api/v1/auth/oidc/start") || return 1
  case $form in "http://$DEX_HOST:$DEX_PORT/"*) ;; *) return 1 ;; esac
  web -L -o /dev/null --data-urlencode login=admin --data-urlencode password=admin "$form" || return 1
  CSRF=$(web "http://localhost:$UI_PORT/api/v1/auth/me" | sed -nE 's/.*"csrfToken":"([^"]+)".*/\1/p')
  [ -n "$CSRF" ]
}

# clickhouse_sql: runs the statement on stdin. The login goes in a file, out of `ps`.
clickhouse_sql() {
  printf 'user = "aduana:%s"\n' "$CLICKHOUSE_PW" >"$TMP/clickhouse"
  curl -fsS -m 20 --noproxy '*' -K "$TMP/clickhouse" --data-binary @- "http://127.0.0.1:$CLICKHOUSE_PORT/"
}

agent_connected() { api GET /clusters | grep -q '"connected":true'; }
gateway_answers() {
  curl -sk -m 5 --noproxy '*' -o /dev/null --resolve "check.$APPS_DOMAIN:$GATEWAY_PORT:127.0.0.1" "https://check.$APPS_DOMAIN:$GATEWAY_PORT/"
}

register_cluster() {
  local out
  cat >"$TMP/cluster.json" <<EOF
{"name":"$CLUSTER_NAME","baseDomain":"$APPS_DOMAIN","gatewayClass":"aduana",
 "gatewayNamespace":"envoy-gateway-system","clusterIssuer":"aduana"}
EOF
  out=$(api POST /clusters "$TMP/cluster.json") || die "registering the cluster failed: $out"
  CLUSTER_ID=$(printf '%s' "$out" | sed -nE 's/.*"cluster":\{"id":"([0-9a-f-]{36})".*/\1/p')
  [ -n "$CLUSTER_ID" ] || die "aduana's answer had no cluster ID"
  # kubectl decodes the JSON string, so the host needs no JSON tool.
  printf '%s' "$out" |
    sed -nE 's/.*"installManifest":("([^"\\]|\\.)*").*/{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x"},"data":{"m":\1}}/p' |
    msb exec "$APPS" --stream -q -- kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml create --dry-run=client -f - -o 'jsonpath={.data.m}' >"$TMP/agent.yaml"
  [ -s "$TMP/agent.yaml" ] || die "aduana's answer had no install manifest"
  apply "$APPS" <"$TMP/agent.yaml"
}

# Logs, and each app's CPU and memory. Request metrics and traces come from an eBPF engine
# that needs kprobes, which microsandbox's kernel is built without, so that container of the
# telemetry pod never starts.
enable_observability() {
  local write_pw read_pw db=aduana_quick_install out sql
  write_pw=$(hex 16) read_pw=$(hex 16)
  for sql in \
    "CREATE DATABASE IF NOT EXISTS $db" \
    "CREATE USER IF NOT EXISTS ${db}_writer IDENTIFIED BY '$write_pw'" \
    "GRANT CREATE DATABASE, CREATE TABLE, CREATE VIEW, SHOW, SELECT, INSERT ON $db.* TO ${db}_writer" \
    "CREATE USER IF NOT EXISTS ${db}_reader IDENTIFIED BY '$read_pw' SETTINGS readonly = 1" \
    "GRANT SELECT ON $db.* TO ${db}_reader"; do
    printf '%s' "$sql" | clickhouse_sql || die "setting up ClickHouse failed"
  done
  cat >"$TMP/telemetry.json" <<EOF
{"enabled":true,
 "store":{"address":"http://$HOST_ALIAS:$CLICKHOUSE_PORT","database":"$db","writeUser":"${db}_writer","readUser":"${db}_reader"},
 "writePassword":"$write_pw","readPassword":"$read_pw",
 "traces":{"on":false,"percent":100,"retentionDays":7},
 "logs":{"on":true,"minLevel":"","exclude":[],"retentionDays":7},
 "metrics":{"on":true,"retentionDays":7},
 "destinations":[]}
EOF
  out=$(api PUT "/clusters/$CLUSTER_ID/telemetry" "$TMP/telemetry.json") || die "turning on observability failed: $out"
}

# --- Commands ---------------------------------------------------------------------------

on_exit() {
  local code=$?
  [ -z "$TMP" ] || rm -rf "$TMP"
  [ "$code" = 0 ] || [ "${CREATED:-}" != 1 ] || cat >&2 <<EOF

The install didn't finish. The microVMs are still there, so you can look at them:
  msb exec $PLATFORM -- kubectl get pods -A
  msb exec $APPS -- kubectl get pods -A
Remove them before trying again:
  curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- uninstall
EOF
}

cmd_install() {
  local vm p url
  for vm in "$PLATFORM" "$APPS"; do
    ! vm_exists "$vm" || die "the microVM $vm already exists. Run this script with start to start it, or uninstall to remove it"
  done
  choose_gateway_port
  for p in "$UI_PORT" "$DEX_PORT" "$CLICKHOUSE_PORT" "$GATEWAY_PORT"; do
    [[ $p =~ ^[0-9]+$ ]] || die "\"$p\" isn't a port"
    ! port_in_use "$p" || die "port $p is in use. Pick another one: see --help"
  done
  resolve_release
  TMP=$(mktemp -d)
  CLICKHOUSE_PW=$(hex 16)

  say "Creating two microVMs for aduana $VERSION ($REGISTRY)"
  CREATED=1
  create_vm "$PLATFORM" "127.0.0.1:$UI_PORT:80" "127.0.0.1:$DEX_PORT:$DEX_PORT" "127.0.0.1:$CLICKHOUSE_PORT:8123"
  # macOS lets everyone bind a port below 1024, but only on all addresses. The microVM's
  # ingress rule still refuses everyone but this machine.
  if [ "$GATEWAY_PORT" -lt 1024 ] && [ "$(uname -s)" = Darwin ]; then
    create_vm "$APPS" "0.0.0.0:$GATEWAY_PORT:443"
  else
    create_vm "$APPS" "127.0.0.1:$GATEWAY_PORT:443"
  fi

  say "Starting Kubernetes in both"
  for vm in "$PLATFORM" "$APPS"; do boot_k3s "$vm"; done
  for vm in "$PLATFORM" "$APPS"; do
    retry 120 k "$vm" get crd helmcharts.helm.cattle.io || die "Kubernetes didn't start in $vm. See: msb exec $vm -- tail /var/log/k3s.log"
  done
  for vm in "$PLATFORM" "$APPS"; do share_cas "$vm"; done
  install_k9s || warn "k9s couldn't be installed. Everything else works without it"
  install_platform
  install_apps_prerequisites

  say "Waiting for aduana (the images take a few minutes to download)"
  retry 600 curl -fsS -m 5 --noproxy '*' "http://localhost:$UI_PORT/api/v1/auth/config" || die "aduana didn't start in 10 minutes"
  retry 180 sign_in || die "signing in to aduana failed"

  say "Waiting for Envoy Gateway and cert-manager"
  retry 600 k "$APPS" -n envoy-gateway-system rollout status deploy/envoy-gateway --timeout=5s || die "Envoy Gateway didn't start in 10 minutes"
  retry 600 k "$APPS" -n cert-manager rollout status deploy/cert-manager-webhook --timeout=5s || die "cert-manager didn't start in 10 minutes"
  retry 60 k "$APPS" get crd gatewayclasses.gateway.networking.k8s.io clusterissuers.cert-manager.io || die "the Gateway API or cert-manager types are missing"
  apply_gateway_class

  say "Connecting the apps cluster to aduana"
  register_cluster
  retry 300 agent_connected || die "the agent didn't connect in 5 minutes. See: msb exec $APPS -- kubectl -n aduana-system logs deploy/aduana-agent"
  retry 300 clickhouse_sql <<<"SELECT 1" || die "ClickHouse didn't start in 5 minutes"
  enable_observability
  say "Waiting for the gateway"
  retry 300 gateway_answers || die "the gateway doesn't answer on port $GATEWAY_PORT"

  url="https://<name>.$APPS_DOMAIN"
  [ "$GATEWAY_PORT" = 443 ] || url="$url:$GATEWAY_PORT"
  cat <<EOF

aduana $VERSION is ready.

  aduana      http://localhost:$UI_PORT
  Sign in     admin / admin   (Admin role)
              user / user     (User role)
  Your apps   $url   (self-signed certificate)

  kubectl     msb exec $PLATFORM -- kubectl get pods -A
              msb exec $APPS -- kubectl get pods -A
  k9s         msb exec -t $PLATFORM -- k9s
              msb exec -t $APPS -- k9s

This is for trying aduana out. Don't put real data or secrets in it.
EOF
  if [ "$GATEWAY_PORT" != 443 ]; then
    warn "aduana's links to your apps have no port. Add :$GATEWAY_PORT to them."
  fi
}

cmd_start() {
  local vm
  for vm in "$PLATFORM" "$APPS"; do
    vm_exists "$vm" || die "there is no microVM $vm. Run the install first"
    if in_vm "$vm" pidof k3s >/dev/null 2>&1; then continue; fi
    msb start "$vm" -q </dev/null >/dev/null 2>&1 || true
    boot_k3s "$vm"
  done
  for vm in "$PLATFORM" "$APPS"; do
    retry 120 k "$vm" get --raw /readyz || die "Kubernetes didn't start in $vm. See: msb exec $vm -- tail /var/log/k3s.log"
  done
  say "Started. aduana takes a minute or so to answer."
}

cmd_stop() {
  local vm
  for vm in "$APPS" "$PLATFORM"; do
    if vm_exists "$vm"; then msb stop "$vm" </dev/null; fi
  done
}

cmd_uninstall() {
  local vm
  for vm in "$APPS" "$PLATFORM"; do
    if vm_exists "$vm"; then msb rm --force "$vm" </dev/null; fi
  done
  say "Removed. The k3s image stays in microsandbox's cache; msb image prune removes unused images."
}

main() {
  local command=install
  case ${1:-} in install | start | stop | uninstall) command=$1; shift ;; esac
  while [ $# -gt 0 ]; do
    case $1 in
      -h | --help) usage; exit 0 ;;
      --*=*) set -- "${1%%=*}" "${1#*=}" "${@:2}"; continue ;;
      --version | --registry | --ui-port | --dex-port | --clickhouse-port | --gateway-port | --cpus | --memory)
        [ -n "${2:-}" ] || die "$1 needs a value" ;;
      *) usage >&2; die "unknown argument: $1" ;;
    esac
    case $1 in
      --version) VERSION=$2 ;;
      --registry) REGISTRY=${2%/} ;;
      --ui-port) UI_PORT=$2 ;;
      --dex-port) DEX_PORT=$2 ;;
      --clickhouse-port) CLICKHOUSE_PORT=$2 ;;
      --gateway-port) GATEWAY_PORT=$2 ;;
      --cpus) CPUS=$2 ;;
      --memory) MEMORY=$2 ;;
    esac
    shift 2
  done
  require_msb
  trap on_exit EXIT
  "cmd_$command"
}

# Called last, so a download cut short runs nothing.
main "$@"
