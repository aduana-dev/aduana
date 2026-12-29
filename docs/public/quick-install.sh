#!/usr/bin/env bash
# Tries out aduana on your own machine, in two Lima virtual machines:
#
#   aduana-platform  k3s with aduana, PostgreSQL, ClickHouse, Dex (sign-in) and an image registry
#   aduana-apps      k3s with Envoy Gateway, cert-manager and the aduana agent
#
#   curl -fsSL https://docs.aduana.dev/quick-install.sh | bash
#
# Run it again to upgrade aduana to the latest release, keeping its data.
#
# Everything runs inside the VMs: nothing is installed on the host, and `uninstall`
# removes it all. For evaluation only. Docs: https://docs.aduana.dev/operator/deployment/quick-install/
set -euo pipefail

PLATFORM=aduana-platform
APPS=aduana-apps
CLUSTER_NAME=quick-install

MIN_LIMA=2.0.0
K3S_VERSION=v1.35.12+k3s1
ENVOY_GATEWAY_VERSION=v1.10.0
CERT_MANAGER_VERSION=v1.21.3
POSTGRES_IMAGE=postgres:18-alpine
CLICKHOUSE_IMAGE=clickhouse/clickhouse-server:26.8-distroless
DEX_IMAGE=ghcr.io/dexidp/dex:v2.46.1
REGISTRY_IMAGE=registry:3.1.5
PODINFO_IMAGE=ghcr.io/stefanprodan/podinfo:7.1.0
VALKEY_IMAGE=docker.io/valkey/valkey:9.1.5-alpine
K9S_VERSION=v0.60.0
K9S_SHA256_ARM64=02f77292730706f30448a7ed30024558505b889a8d04d0a33fbb89ee9a1d3acc
K9S_SHA256_AMD64=5a85507b091a02d5891c90c2265d94f3ceb87b37bd9104f463fb919e7d71c53d

# The oldest release whose API this script speaks.
MIN_VERSION=0.12.0

# Names that resolve to 127.0.0.1 in public DNS.
LOOPBACK_DOMAIN=127-0-0-1.sslip.io
APPS_DOMAIN="apps.$LOOPBACK_DOMAIN"
DEX_HOST="dex.$LOOPBACK_DOMAIN"
# The host, as the VMs see it.
HOST_ALIAS=host.lima.internal
# Where macOS keeps Rosetta for Linux VMs, once Rosetta is installed.
ROSETTA=/Library/Apple/usr/libexec/oah/RosettaLinux/rosetta

VERSION=""
# Where releases are published: the chart, and the images it runs. An upgrade without
# --registry keeps using the one aduana was installed from.
DEFAULT_REGISTRY=ghcr.io/aduana-dev
REGISTRY=""
UI_PORT=9080
DEX_PORT=9556
CLICKHOUSE_PORT=9123
REGISTRY_PORT=9500
# Whose public GitHub repos apps can be built from. Empty is everyone's.
GITHUB_OWNERS=""
GATEWAY_PORT=""
EXAMPLE=1
CPUS=4
MEMORY=4G
DISK=30G
TMP=""
# The options given that only a new install can use.
INSTALL_ONLY=""

usage() {
  cat <<EOF
Usage: quick-install.sh [command] [options]

Commands:
  install      Create both VMs, connect them and deploy an example project (default).
               When they already exist, upgrade aduana in them and keep all data
  start        Start them again, after a stop or a reboot
  stop         Stop them and keep their data
  uninstall    Remove them and all their data

Options for install and upgrades:
  --version <version>        aduana release, such as 0.12.0 (default: the latest)
  --registry <registry>      Where its chart and images are published (default: $DEFAULT_REGISTRY)

Options for a new install:
  --ui-port <port>           Port for aduana (default: $UI_PORT)
  --dex-port <port>          Port for the sign-in page (default: $DEX_PORT)
  --clickhouse-port <port>   Port for ClickHouse (default: $CLICKHOUSE_PORT)
  --registry-port <port>     Port for the image registry that builds push to (default: $REGISTRY_PORT)
  --gateway-port <port>      Port for your apps (default: 443, or 8443 where 443 needs root)
  --cpus <n>                 CPUs of each VM (default: $CPUS)
  --memory <size>            Memory of each VM (default: $MEMORY)
  --github-owners <names>    Only build public repos of these GitHub users or organizations,
                             separated by commas (default: all; up to 0.16.0, aduana-dev)
  --no-example               Don't create the example project
  -h, --help                 Show this help
EOF
}

say() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# vm_sh <vm> <command...>: runs as root in the VM, with this shell's stdin.
vm_sh() { local vm=$1; shift; limactl shell --workdir / "$vm" sudo "$@"; }
# in_vm <vm> <command...>: no stdin, which holds this script under `curl | bash`.
in_vm() { vm_sh "$@" </dev/null; }
k() { local vm=$1; shift; in_vm "$vm" k3s kubectl "$@"; }
# apply <vm>: applies the manifest on stdin.
apply() { vm_sh "$1" k3s kubectl apply -f - >/dev/null; }

# retry <seconds> <command...>: until it succeeds.
retry() {
  local deadline=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep 2
  done
}

vm_exists() { limactl list -q 2>/dev/null | grep -qxF "$1"; }
hex() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }
port_in_use() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# at_least <a> <b>: a >= b, for plain x.y.z versions.
at_least() { [ "$(printf '%s\n%s\n' "$1" "$2" | sort -t. -k1,1n -k2,2n -k3,3n | head -1)" = "$2" ]; }

require_lima() {
  local version
  command -v curl >/dev/null || die "curl is required"
  command -v limactl >/dev/null || die "Lima is required. Install it (on macOS: brew install lima), then run this again.
  Linux and Windows: https://docs.aduana.dev/operator/deployment/quick-install/#install-lima"
  version=$(limactl --version | sed -nE 's/.* v?([0-9]+\.[0-9]+\.[0-9]+).*/\1/p')
  [ -z "$version" ] || at_least "$version" "$MIN_LIMA" || die "Lima $MIN_LIMA or later is required, and this is $version"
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

# --- VMs --------------------------------------------------------------------------------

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

# host_cas: the CAs this machine trusts beyond the usual ones, in PEM. Without them,
# downloads in the VMs fail behind a proxy that inspects TLS.
host_cas() {
  local pem
  if [ "$(uname -s)" = Darwin ]; then
    mkdir -p "$TMP/cas"
    security find-certificate -a -p /Library/Keychains/System.keychain 2>/dev/null |
      awk -v dir="$TMP/cas" '/BEGIN CERT/ {n++} n {print > (dir "/" n ".pem")}'
    for pem in "$TMP"/cas/*.pem; do
      # The keychain also holds certificates that aren't CAs, or that macOS doesn't trust.
      if openssl x509 -in "$pem" -noout -text 2>/dev/null | grep -q 'CA:TRUE' &&
        security verify-cert -c "$pem" >/dev/null 2>&1; then cat "$pem"; fi
    done
  else
    cat /usr/local/share/ca-certificates/*.crt /etc/pki/ca-trust/source/anchors/* 2>/dev/null || true
  fi
}

# rosetta_ready: this is a Mac with Apple silicon that has Rosetta for Linux VMs.
rosetta_ready() { [ "$(uname -sm)" = "Darwin arm64" ] && [ -x "$ROSETTA" ]; }

# create_vm <name> <host port:guest port...>
create_vm() {
  local vm=$1 p; shift
  {
    cat <<EOF
minimumLimaVersion: $MIN_LIMA
base: ["template:_images/ubuntu-24.04"]
cpus: $CPUS
memory: "$MEMORY"
disk: "$DISK"
mounts: []
containerd: {system: false, user: false}
EOF
    # On Apple silicon the VMs are arm64, and an app whose image is built only for Intel
    # processors fails with "exec format error". Rosetta runs those, in the VM that runs
    # apps. Lima installs Rosetta itself when it's missing, which can wait for an answer
    # nobody sees, so this is only for a Mac that has it.
    if [ "$vm" = "$APPS" ] && rosetta_ready; then
      printf 'vmType: vz\nvmOpts:\n  vz:\n    rosetta: {enabled: true, binfmt: true}\n'
    fi
    # Written into the VM's configuration, as Lima reads it again at every start.
    if [ -s "$TMP/cas.pem" ]; then
      printf 'caCerts:\n  certs:\n'
      awk '/BEGIN CERT/ {print "    - |"; on = 1} on {print "      " $0} /END CERT/ {on = 0}' "$TMP/cas.pem"
    fi
    # Lima listens on 127.0.0.1. For ports below 1024 on macOS it has to listen on every
    # address, and refuses everyone but this machine. The last rule keeps the VM's other
    # ports, such as the Kubernetes API's, off the host.
    echo 'portForwards:'
    for p in "$@"; do echo "  - {hostPort: ${p%%:*}, guestPort: ${p##*:}, static: true}"; done
    echo '  - {guestIP: 0.0.0.0, guestIPMustBeZero: false, guestPortRange: [1, 65535], ignore: true}'
  } >"$TMP/$vm.yaml"
  # Lima waits forever on a download that stops halfway, so try again when it does.
  local try
  for try in 1 2 3; do
    if create_or_stall "$vm"; then return; fi
    limactl delete --force "$vm" </dev/null >/dev/null 2>&1 || true
    [ "$try" = 3 ] || warn "creating $vm failed or stopped halfway. Trying again"
  done
  tail -5 "$TMP/$vm.log" >&2
  die "the VM $vm couldn't be created"
}

# create_or_stall <vm>: gives up when Lima's cache hasn't grown for two minutes.
create_or_stall() {
  local pid size last="" since=$SECONDS cache="${XDG_CACHE_HOME:-$HOME/.cache}/lima"
  [ "$(uname -s)" != Darwin ] || cache="$HOME/Library/Caches/lima"
  limactl create --tty=false --name="$1" "$TMP/$1.yaml" </dev/null >"$TMP/$1.log" 2>&1 &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    size=$(du -sk "$cache" 2>/dev/null | cut -f1)
    if [ "$size" != "$last" ]; then last=$size since=$SECONDS; fi
    if [ $((SECONDS - since)) -gt 120 ]; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      return 1
    fi
    sleep 1
  done
  wait "$pid"
}

# start_vms: both at once.
start_vms() {
  local vm pids="" pid failed=0
  for vm in "$PLATFORM" "$APPS"; do
    limactl start --tty=false "$vm" </dev/null >"$TMP/$vm.log" 2>&1 &
    pids="$pids $!"
  done
  for pid in $pids; do wait "$pid" || failed=1; done
  [ "$failed" = 0 ] || { tail -n 5 "$TMP/$PLATFORM.log" "$TMP/$APPS.log" >&2; die "the VMs didn't start"; }
}

# k3s runs as a systemd service, so it starts with the VM.
install_k3s() { # <vm>
  vm_sh "$1" sh -s >"$TMP/$1.log" 2>&1 <<EOF || { tail -5 "$TMP/$1.log" >&2; die "Kubernetes couldn't be installed in $1"; }
set -e
# For kubectl and k9s in a login shell, without sudo. Only this VM's own user is in here.
echo 'export KUBECONFIG=/etc/rancher/k3s/k3s.yaml' >/etc/profile.d/kubeconfig.sh
curl -sfL https://get.k3s.io -o /tmp/install-k3s.sh
# Containerd refuses plain HTTP unless told. Only the apps VM pulls from this registry.
mkdir -p /etc/rancher/k3s
cat >/etc/rancher/k3s/registries.yaml <<'YAML'
mirrors: {"$HOST_ALIAS:$REGISTRY_PORT": {endpoint: ["http://$HOST_ALIAS:$REGISTRY_PORT"]}}
YAML
INSTALL_K3S_VERSION='$K3S_VERSION' INSTALL_K3S_EXEC='server --disable traefik --write-kubeconfig-mode 644' sh /tmp/install-k3s.sh
EOF
}

# k9s, to look around each cluster. The VM checks it, as hosts differ in sha256 tools.
install_k9s() {
  local arch=amd64 sum=$K9S_SHA256_AMD64 vm
  case $(uname -m) in arm64 | aarch64) arch=arm64 sum=$K9S_SHA256_ARM64 ;; esac
  curl -fsSL -m 300 -o "$TMP/k9s.tar.gz" \
    "https://github.com/derailed/k9s/releases/download/$K9S_VERSION/k9s_Linux_$arch.tar.gz" || return 1
  for vm in "$PLATFORM" "$APPS"; do
    vm_sh "$vm" sh -c "cat > /tmp/k9s.tar.gz && echo '$sum  /tmp/k9s.tar.gz' | sha256sum -c - &&
      tar -xzf /tmp/k9s.tar.gz -C /usr/local/bin k9s && rm /tmp/k9s.tar.gz" <"$TMP/k9s.tar.gz" >/dev/null || return 1
  done
}

# Helm runs in a pod, which has a CA bundle of its own: give it the VM's.
share_cas() { # <vm>
  in_vm "$1" sh -c 'k3s kubectl -n kube-system create configmap host-cas \
    --from-file=ca-bundle.crt=/etc/ssl/certs/ca-certificates.crt' >/dev/null
}

# --- Platform cluster -------------------------------------------------------------------

# registry_login: the registry's login as an htpasswd line. The VM hashes it, as hosts may
# lack a tool that knows bcrypt. The password goes over stdin, out of `ps`.
registry_login() {
  # shellcheck disable=SC2016
  printf '%s %s' "$REGISTRY_PW" "$(hex 10)" |
    vm_sh "$PLATFORM" perl -e '($pw, $salt) = split / /, <STDIN>; print "aduana:", crypt($pw, "\$2b\$10\$$salt.O")'
}

install_platform() {
  local owner_pw app_pw pg_pw oidc_secret trivy_token master_key registry_login
  registry_login=$(registry_login)
  # shellcheck disable=SC2016
  [[ $registry_login == 'aduana:$2b$10$'* ]] || die "the image registry's password couldn't be hashed"
  owner_pw=$(hex 16) app_pw=$(hex 16) pg_pw=$(hex 16) oidc_secret=$(hex 16) trivy_token=$(hex 32)
  master_key=$(head -c 32 /dev/urandom | base64 | tr -d '\n')
  # bcrypt of "admin" and "user".
  # shellcheck disable=SC2016
  local admin_hash='$2a$10$KqUU8QvWwyhBSh6tvSAZOeiOEL/tuJ15IECKd1WQ5v9f9WdpcpiLG'
  # shellcheck disable=SC2016
  local user_hash='$2a$10$SmGOQkZmKrvIe.gCMcDxdeajHwF7HLrAj8qPSxWG59WglFjUkXMjy'

  apply "$PLATFORM" <<EOF
apiVersion: v1
kind: Namespace
metadata: {name: aduana, annotations: {quick-install: unfinished}}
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
metadata: {name: registry, namespace: aduana}
stringData: {password: $REGISTRY_PW, htpasswd: '$registry_login'}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: registry, namespace: aduana}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: registry, namespace: aduana}
spec:
  strategy: {type: Recreate}
  selector: {matchLabels: {app: registry}}
  template:
    metadata: {labels: {app: registry}}
    spec:
      # Without this, Kubernetes sets REGISTRY_PORT and such from the Service's name, and the
      # registry reads those as its own settings.
      enableServiceLinks: false
      containers:
        - name: registry
          image: $REGISTRY_IMAGE
          env:
            - {name: REGISTRY_AUTH, value: htpasswd}
            - {name: REGISTRY_AUTH_HTPASSWD_REALM, value: aduana}
            - {name: REGISTRY_AUTH_HTPASSWD_PATH, value: /auth/htpasswd}
            - {name: OTEL_TRACES_EXPORTER, value: none}
            - {name: REGISTRY_LOG_LEVEL, value: warn}
          ports: [{containerPort: 5000}]
          readinessProbe: {httpGet: {path: /, port: 5000}, periodSeconds: 2}
          volumeMounts:
            - {name: data, mountPath: /var/lib/registry}
            - {name: auth, mountPath: /auth}
      volumes:
        - {name: data, persistentVolumeClaim: {claimName: registry}}
        - {name: auth, secret: {secretName: registry, items: [{key: htpasswd, path: htpasswd}]}}
---
apiVersion: v1
kind: Service
metadata: {name: registry, namespace: aduana}
spec: {type: LoadBalancer, selector: {app: registry}, ports: [{port: 5000}]}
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
apiVersion: v1
kind: Secret
metadata: {name: aduana-secrets, namespace: aduana}
stringData:
  ADUANA_MASTER_KEY: "$master_key"
  ADUANA_DATABASE_URL: "postgres://aduana_app:$app_pw@postgres:5432/aduana"
  ADUANA_MIGRATE_DATABASE_URL: "postgres://aduana_owner:$owner_pw@postgres:5432/aduana"
  ADUANA_OIDC_CLIENT_SECRET: "$oidc_secret"
  ADUANA_TRIVY_SERVER_TOKEN: "$trivy_token"
EOF
  apply_aduana
}

# apply_aduana: the release itself. Kubernetes installs it, or upgrades the one that's there.
apply_aduana() {
  apply "$PLATFORM" <<EOF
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
    secrets: {existingSecret: aduana-secrets}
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

# send <method> <path> <body file>: prints the answer only when it's an error.
send() {
  local out
  out=$(api "$@") || { printf '%s\n' "$out" >&2; return 1; }
}

# new_id <path> <body file>: creates something and prints its ID.
new_id() {
  local out id
  out=$(api POST "$1" "$2") || { printf '%s\n' "$out" >&2; return 1; }
  id=$(printf '%s' "$out" | sed -nE 's/^\{"id":"([0-9a-f-]{36})".*/\1/p')
  [ -n "$id" ] && printf '%s' "$id"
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

# agent_updated: this cluster's agent is connected, at the version aduana expects. Others
# may have been registered since, so it reads the fields that follow this one's name.
agent_updated() {
  local out
  out=$(api GET /clusters) || return 1
  out=${out#*"\"name\":\"$CLUSTER_NAME\""}
  case ${out#*'"connected":'} in true*) ;; *) return 1 ;; esac
  case ${out#*'"outdated":'} in false*) ;; *) return 1 ;; esac
}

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
  printf '%s' "$out" | apply_agent
}

# apply_agent: applies the agent's manifest from aduana's answer on stdin.
apply_agent() {
  # kubectl decodes the JSON string, so the host needs no JSON tool.
  sed -nE 's/.*"(installManifest|manifest)":("([^"\\]|\\.)*").*/{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x"},"data":{"m":\2}}/p' |
    vm_sh "$APPS" k3s kubectl create --dry-run=client -f - -o 'jsonpath={.data.m}' >"$TMP/agent.yaml"
  [ -s "$TMP/agent.yaml" ] || die "aduana's answer had no install manifest"
  apply "$APPS" <"$TMP/agent.yaml"
}

registry_answers() {
  printf 'user = "aduana:%s"\n' "$REGISTRY_PW" >"$TMP/registry"
  curl -fsS -m 5 --noproxy '*' -K "$TMP/registry" -o /dev/null "http://127.0.0.1:$REGISTRY_PORT/v2/"
}

# connect_registry: the cluster's builds push to the registry, and its nodes pull from it.
# aduana, the builds and the nodes all have to know it by the same address.
connect_registry() {
  local source
  cat >"$TMP/source.json" <<EOF
{"name":"Quick install registry","provider":"generic","address":"$HOST_ALIAS:$REGISTRY_PORT",
 "username":"aduana","secret":"$REGISTRY_PW","insecure":true}
EOF
  source=$(new_id /registry-sources "$TMP/source.json") || die "adding the image registry to aduana failed"
  printf '{"sourceId":"%s"}' "$source" >"$TMP/cluster-registry.json"
  send PUT "/clusters/$CLUSTER_ID/registry" "$TMP/cluster-registry.json" || die "setting the cluster's image registry failed"
}

# github_connection <owners>: without a token, so only public repos.
github_connection() {
  local owners=""
  [ -z "$1" ] || owners="\"${1//,/\",\"}\""
  printf '{"name":"GitHub","provider":"github","anonymous":true,"allowedOwners":[%s]}' "$owners" >"$TMP/github.json"
  send POST /git-connections "$TMP/github.json"
}

# Releases up to 0.16.0 refuse a connection without a token that allows everyone.
connect_github() {
  if [ -z "$GITHUB_OWNERS" ] && github_connection "" 2>/dev/null; then return; fi
  github_connection "${GITHUB_OWNERS:-aduana-dev}"
}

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
 "traces":{"on":true,"percent":100,"retentionDays":7},
 "logs":{"on":true,"minLevel":"","exclude":[],"retentionDays":7},
 "metrics":{"on":true,"retentionDays":7},
 "destinations":[]}
EOF
  out=$(api PUT "/clusters/$CLUSTER_ID/telemetry" "$TMP/telemetry.json") || die "turning on observability failed: $out"
}

# --- Example project --------------------------------------------------------------------

# example_app <name>: creates an app from the spec on stdin, and prints its ID. Its security
# gate is off: it would hold the first deploy for a scan, and refuse these images once
# someone finds a serious vulnerability in them. Scans still run and show what they find.
example_app() {
  local id
  printf '{"name":"%s","spec":%s}' "$1" "$(cat)" >"$TMP/app.json"
  id=$(new_id "$EXAMPLE_PATH/apps" "$TMP/app.json") || return 1
  echo '{"blockVulnerabilities":false,"minSeverity":"high","blockSecrets":false}' >"$TMP/gate.json"
  send PUT "$EXAMPLE_PATH/apps/$id/security-gate" "$TMP/gate.json" || return 1
  printf '%s' "$id"
}

# peer <app> <port>: a network rule for one app of the example. The port is always the one
# on the receiving side: the other app's in an egress rule, its own in an ingress rule.
peer() {
  printf '{"peers":[{"kind":"workload","environment":"%s","app":"%s","ports":[{"protocol":"TCP","port":%s}]}]}' "$EXAMPLE_ENV" "$1" "$2"
}

# example_network <app ID> <ingress rule> <egress rule>
example_network() {
  printf '{"ingress":[%s],"egress":[%s]}' "$2" "$3" >"$TMP/network.json"
  send PUT "$EXAMPLE_PATH/apps/$1/network" "$TMP/network.json"
}

# create_example: visitor -> web -> api -> cache, with web on a public address. Every step
# returns on failure by itself, as `set -e` is off in a function called with ||.
create_example() {
  local project web api_app cache visitor
  echo '{"name":"Example"}' >"$TMP/project.json"
  project=$(new_id /projects "$TMP/project.json") || return 1
  printf '{"name":"dev","clusterId":"%s"}' "$CLUSTER_ID" >"$TMP/environment.json"
  EXAMPLE_ENV=$(new_id "/projects/$project/environments" "$TMP/environment.json") || return 1
  EXAMPLE_PATH="/projects/$project/environments/$EXAMPLE_ENV"

  # An app must exist before another one refers to it, so the last in line comes first.
  cache=$(example_app cache <<EOF
{"image":"$VALKEY_IMAGE","port":6379,
 "resources":{"cpu":"50m","memory":"128Mi"},
 "appSecurity":{"user":999,"group":1000,"fsGroup":1000},
 "deploy":{"workload":"stateful"},"volume":{"mountPath":"/data","sizeGi":1},
 "health":{"type":"tcp","initialDelaySeconds":1,"periodSeconds":10}}
EOF
  ) || return 1
  api_app=$(example_app api <<EOF
{"image":"$PODINFO_IMAGE","port":9898,
 "resources":{"cpu":"50m","memory":"128Mi"},"appSecurity":{"user":100},
 "variables":{"PODINFO_CACHE_SERVER":"redis://\${{ cache.E_PRIVATE_DOMAIN }}:6379"},
 "health":{"type":"http","path":"/readyz","initialDelaySeconds":1,"periodSeconds":10}}
EOF
  ) || return 1
  web=$(example_app web <<EOF
{"image":"$PODINFO_IMAGE","port":9898,
 "resources":{"cpu":"50m","memory":"128Mi"},"appSecurity":{"user":100},
 "variables":{"PODINFO_BACKEND_URL":"http://\${{ api.E_PRIVATE_DOMAIN }}:9898/cache/greeting","PODINFO_UI_MESSAGE":"Hello from aduana"},
 "routes":[{"host":"$EXAMPLE_HOST","path":"/"}],
 "health":{"type":"http","path":"/readyz","initialDelaySeconds":1,"periodSeconds":10}}
EOF
  ) || return 1
  visitor=$(example_app visitor <<EOF
{"image":"$PODINFO_IMAGE","port":0,
 "resources":{"cpu":"50m","memory":"64Mi"},"appSecurity":{"user":100},
 "variables":{"WEB_URL":"http://\${{ web.E_PRIVATE_DOMAIN }}:9898/echo"},
 "command":["sh","-c","trap exit TERM; while sleep 5; do if curl -fs -m 5 -o /dev/null -d hello \"\$WEB_URL\"; then echo web answered; else echo web did not answer; fi; done"]}
EOF
  ) || return 1

  # Apps are closed until both sides allow a connection.
  example_network "$visitor" "" "$(peer web 9898)" || return 1
  example_network "$web" "$(peer visitor 9898)" "$(peer api 9898)" || return 1
  example_network "$api_app" "$(peer web 9898)" "$(peer cache 6379)" || return 1
  example_network "$cache" "$(peer api 6379)" "" || return 1
  printf '{"positions":{"%s":{"x":0,"y":0},"%s":{"x":480,"y":0},"%s":{"x":960,"y":0},"%s":{"x":0,"y":260}}}' \
    "$web" "$api_app" "$cache" "$visitor" >"$TMP/layout.json"
  send PUT "$EXAMPLE_PATH/layout" "$TMP/layout.json" || return 1

  echo '{"message":"Example from the quick install"}' >"$TMP/deploy.json"
  send POST "$EXAMPLE_PATH/deploy" "$TMP/deploy.json"
}

# Through every app: web calls api, which writes to cache.
example_answers() {
  curl -fsk -m 5 --noproxy '*' --resolve "$EXAMPLE_HOST:$GATEWAY_PORT:127.0.0.1" -d hello "https://$EXAMPLE_HOST:$GATEWAY_PORT/echo" |
    grep -q '"status": *202'
}

# --- Commands ---------------------------------------------------------------------------

on_exit() {
  local code=$?
  [ -z "$TMP" ] || rm -rf "$TMP"
  [ "$code" = 0 ] || [ "${UPGRADING:-}" != 1 ] || cat >&2 <<EOF

The upgrade didn't finish. Your data is still there. Run the same command again to continue, or look at what's wrong:
  limactl shell --workdir / $PLATFORM kubectl get pods -A
  limactl shell --workdir / $PLATFORM kubectl -n kube-system logs job/helm-install-aduana
  limactl shell --workdir / $APPS kubectl get pods -A
EOF
  [ "$code" = 0 ] || [ "${CREATED:-}" != 1 ] || cat >&2 <<EOF

The install didn't finish. The VMs are still there, so you can look at them:
  limactl shell --workdir / $PLATFORM kubectl get pods -A
  limactl shell --workdir / $APPS kubectl get pods -A
Remove them before trying again:
  curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- uninstall
EOF
}

cmd_install() {
  local vm p url found=0 example="" EXAMPLE_HOST="example.$APPS_DOMAIN" EXAMPLE_PATH="" EXAMPLE_ENV=""
  for vm in "$PLATFORM" "$APPS"; do
    if vm_exists "$vm"; then found=$((found + 1)); fi
  done
  case $found in
    2) cmd_upgrade; return ;;
    1) die "only one of the VMs $PLATFORM and $APPS exists, so there is no complete install to upgrade. Run this script with uninstall, which deletes all its data, then install again" ;;
  esac
  REGISTRY=${REGISTRY:-$DEFAULT_REGISTRY}
  choose_gateway_port
  for p in "$UI_PORT" "$DEX_PORT" "$CLICKHOUSE_PORT" "$REGISTRY_PORT" "$GATEWAY_PORT"; do
    [[ $p =~ ^[0-9]+$ ]] || die "\"$p\" isn't a port"
    ! port_in_use "$p" || die "port $p is in use. Pick another one: see --help"
  done
  resolve_release
  TMP=$(mktemp -d)
  CLICKHOUSE_PW=$(hex 16) REGISTRY_PW=$(hex 16)

  say "Creating two VMs for aduana $VERSION ($REGISTRY). The first time, this downloads Ubuntu (600 MB)"
  CREATED=1
  host_cas >"$TMP/cas.pem"
  create_vm "$PLATFORM" "$UI_PORT:80" "$DEX_PORT:$DEX_PORT" "$CLICKHOUSE_PORT:8123" "$REGISTRY_PORT:5000"
  create_vm "$APPS" "$GATEWAY_PORT:443"
  start_vms

  say "Starting Kubernetes in both"
  install_k3s "$PLATFORM" & p=$!
  install_k3s "$APPS"
  wait "$p" || exit 1
  for vm in "$PLATFORM" "$APPS"; do
    retry 120 k "$vm" get crd helmcharts.helm.cattle.io || die "Kubernetes didn't start in $vm. See: limactl shell --workdir / $vm sudo journalctl -u k3s"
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
  retry 300 agent_connected || die "the agent didn't connect in 5 minutes. See: limactl shell --workdir / $APPS kubectl -n aduana-system logs deploy/aduana-agent"
  retry 300 clickhouse_sql <<<"SELECT 1" || die "ClickHouse didn't start in 5 minutes"
  enable_observability
  retry 300 registry_answers || die "the image registry didn't start in 5 minutes"
  connect_registry
  connect_github || warn "GitHub couldn't be connected. Add it in aduana, under Git sources"
  say "Waiting for the gateway"
  retry 300 gateway_answers || die "the gateway doesn't answer on port $GATEWAY_PORT"
  k "$PLATFORM" annotate namespace aduana quick-install- >/dev/null

  url="https://<name>.$APPS_DOMAIN"
  [ "$GATEWAY_PORT" = 443 ] || url="$url:$GATEWAY_PORT"
  # aduana works without the example, so a problem with it doesn't fail the install.
  if [ "$EXAMPLE" = 1 ]; then
    say "Deploying the example project"
    if ! create_example; then
      warn "the example project couldn't be set up. Everything else works without it"
    else
      example="
  Example     ${url/<name>/example}   (the project Example, in aduana)"
      retry 300 example_answers || warn "the example doesn't answer yet. Open the project Example in aduana to see why"
    fi
  fi
  cat <<EOF

aduana $VERSION is ready.

  aduana      http://localhost:$UI_PORT
  Sign in     admin / admin   (Admin role)
              user / user     (User role)
  Your apps   $url   (self-signed certificate)$example

  kubectl     limactl shell --workdir / $PLATFORM kubectl get pods -A
              limactl shell --workdir / $APPS kubectl get pods -A
  k9s         limactl shell --workdir / $PLATFORM k9s
              limactl shell --workdir / $APPS k9s

This is for trying aduana out. Don't put real data or secrets in it.
EOF
  if [ "$GATEWAY_PORT" != 443 ]; then
    warn "aduana's links to your apps have no port. Add :$GATEWAY_PORT to them."
  fi
}

# aduana_updated: the pods of the new release have replaced the old ones.
aduana_updated() {
  local image name
  image=$(k "$PLATFORM" -n aduana get deploy aduana-backend -o 'jsonpath={.spec.template.spec.containers[0].image}') || return 1
  [ "$image" = "$REGISTRY/aduana-backend:$VERSION" ] || return 1
  for name in backend web trivy; do
    k "$PLATFORM" -n aduana rollout status "deploy/aduana-$name" --timeout=5s || return 1
  done
}

# cmd_upgrade: moves aduana and its agent to another release. What else runs in the VMs stays
# as it was installed. Every step can be repeated, so running it again finishes an upgrade
# that was interrupted.
cmd_upgrade() {
  local values from chart out broken="Run this script with uninstall, which deletes all its data, then install again"
  [ -z "$INSTALL_ONLY" ] || warn "aduana is already installed, so these options change nothing:$INSTALL_ONLY"
  TMP=$(mktemp -d)
  say "aduana is already installed. Starting its VMs, if they're stopped"
  start_all

  [ "$(k "$PLATFORM" get namespace aduana --ignore-not-found -o 'jsonpath={.metadata.annotations.quick-install}')" != unfinished ] ||
    die "the install in these VMs didn't finish, so it can't be upgraded. $broken"
  from=$(k "$PLATFORM" -n kube-system get helmcharts.helm.cattle.io aduana --ignore-not-found -o 'jsonpath={.spec.version}')
  [ -n "$from" ] || die "the install in these VMs didn't finish, so it can't be upgraded. $broken"
  # The first quick installs kept the secrets in the chart's values, which it now refuses.
  k "$PLATFORM" -n aduana get secret aduana-secrets >/dev/null 2>&1 ||
    die "this install was made by an early version of this script, and can't be upgraded. $broken"

  chart=$(k "$PLATFORM" -n kube-system get helmcharts.helm.cattle.io aduana -o 'jsonpath={.spec.chart}')
  values=$(k "$PLATFORM" -n kube-system get helmcharts.helm.cattle.io aduana -o 'jsonpath={.spec.valuesContent}')
  chart=${chart#oci://}
  REGISTRY=${REGISTRY:-${chart%/charts/aduana}}
  UI_PORT=$(printf '%s\n' "$values" | sed -nE 's|^publicUrl: http://localhost:([0-9]+)$|\1|p')
  DEX_PORT=$(printf '%s\n' "$values" | sed -nE "s|.*http://$DEX_HOST:([0-9]+)/dex.*|\1|p")
  [ -n "$UI_PORT" ] && [ -n "$DEX_PORT" ] || die "can't tell which ports this install uses, as its settings were changed"

  resolve_release
  # The database is migrated on the way up, and older releases can't read it.
  at_least "$VERSION" "$from" || die "aduana $from is installed, and going back to $VERSION isn't supported"

  UPGRADING=1
  if [ "$VERSION" = "$from" ]; then
    say "aduana $VERSION is the release that's installed. Checking that everything runs it"
  else
    say "Upgrading aduana from $from to $VERSION (the images take a few minutes to download)"
  fi
  apply_aduana
  retry 600 aduana_updated || die "aduana $VERSION didn't start in 10 minutes"
  retry 180 sign_in || die "signing in to aduana failed"

  say "Upgrading the agent in the apps cluster"
  out=$(api GET /clusters) || die "aduana didn't list its clusters: $out"
  CLUSTER_ID=$(printf '%s' "$out" | sed -nE "s/.*\"id\":\"([0-9a-f-]{36})\",\"name\":\"$CLUSTER_NAME\",\"role\":.*/\1/p")
  [ -n "$CLUSTER_ID" ] || die "the cluster $CLUSTER_NAME isn't in aduana anymore, so its agent can't be upgraded"
  out=$(api GET "/clusters/$CLUSTER_ID/upgrade") || die "aduana didn't give the agent's manifest: $out"
  printf '%s' "$out" | apply_agent
  retry 300 k "$APPS" -n aduana-system rollout status deploy/aduana-agent --timeout=5s || die "the new agent didn't start in 5 minutes"
  retry 300 agent_updated || die "the agent didn't connect in 5 minutes. See: limactl shell --workdir / $APPS kubectl -n aduana-system logs deploy/aduana-agent"

  if [ "$VERSION" = "$from" ]; then out="aduana $VERSION is up to date."; else out="aduana was upgraded from $from to $VERSION."; fi
  cat <<EOF

$out Your projects, apps and settings are as they were.

  aduana      http://localhost:$UI_PORT
EOF
}

# start_all: starts both VMs, and waits for Kubernetes in them.
start_all() {
  local vm
  start_vms
  for vm in "$PLATFORM" "$APPS"; do
    retry 120 k "$vm" get --raw /readyz || die "Kubernetes didn't start in $vm. See: limactl shell --workdir / $vm sudo journalctl -u k3s"
  done
}

cmd_start() {
  local vm
  for vm in "$PLATFORM" "$APPS"; do
    vm_exists "$vm" || die "there is no VM $vm. Run the install first"
  done
  TMP=$(mktemp -d)
  start_all
  say "Started. aduana takes a minute or two to answer."
}

cmd_stop() {
  local vm
  for vm in "$APPS" "$PLATFORM"; do
    if vm_exists "$vm"; then limactl stop "$vm" </dev/null 2>/dev/null || true; fi
  done
  say "Stopped"
}

cmd_uninstall() {
  local vm
  for vm in "$APPS" "$PLATFORM"; do
    if vm_exists "$vm"; then limactl delete --force "$vm" </dev/null 2>/dev/null || die "$vm couldn't be removed. Try: limactl delete --force $vm"; fi
  done
  say "Removed. Lima keeps the Ubuntu image it downloaded; limactl prune removes it."
}

main() {
  local command=install
  case ${1:-} in install | start | stop | uninstall) command=$1; shift ;; esac
  while [ $# -gt 0 ]; do
    case $1 in
      -h | --help) usage; exit 0 ;;
      --no-example) EXAMPLE=0 INSTALL_ONLY="$INSTALL_ONLY $1"; shift; continue ;;
      --*=*) set -- "${1%%=*}" "${1#*=}" "${@:2}"; continue ;;
      --version | --registry | --ui-port | --dex-port | --clickhouse-port | --registry-port | --github-owners | --gateway-port | --cpus | --memory)
        [ -n "${2:-}" ] || die "$1 needs a value" ;;
      *) usage >&2; die "unknown argument: $1" ;;
    esac
    case $1 in --version | --registry) ;; *) INSTALL_ONLY="$INSTALL_ONLY $1" ;; esac
    case $1 in
      --version) VERSION=$2 ;;
      --registry) REGISTRY=${2%/} ;;
      --ui-port) UI_PORT=$2 ;;
      --dex-port) DEX_PORT=$2 ;;
      --clickhouse-port) CLICKHOUSE_PORT=$2 ;;
      --registry-port) REGISTRY_PORT=$2 ;;
      --github-owners)
        [[ $2 =~ ^[A-Za-z0-9-]+(,[A-Za-z0-9-]+)*$ ]] || die "--github-owners takes names separated by commas, such as octocat,my-org"
        GITHUB_OWNERS=$2 ;;
      --gateway-port) GATEWAY_PORT=$2 ;;
      --cpus) CPUS=$2 ;;
      --memory) MEMORY=$2 ;;
    esac
    shift 2
  done
  require_lima
  trap on_exit EXIT
  "cmd_$command"
}

# Called last, so a download cut short runs nothing.
main "$@"
