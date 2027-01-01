#!/usr/bin/env bash
# A local cluster for development, in a Lima virtual machine. It is shaped like a real
# target: k3s, Envoy Gateway and cert-manager. It stands in for a cluster that already
# exists; aduana never creates clusters.
#
#   cluster.sh up        Create or start the VM, build the agent and load it, and connect the
#                        cluster to the aduana that `make watch` runs. Run it again after
#                        changing the agent: it rebuilds the image and restarts the agent.
#                        It also runs an image registry for builds and turns observability
#                        on, with Compose's ClickHouse as the store.
#   cluster.sh example   Deploy an example project to the cluster.
#   cluster.sh delete    Delete the VM.
#
# It needs Lima, and Docker to build the agent. Nothing else is installed on the host.
# The settings are listed under "Local environment variables" in the docs' Development
# setup page. It signs in to aduana as Dex's development admin.
set -euo pipefail

NAME=${ADUANA_CLUSTER_NAME:-aduana-dev}
URL=${ADUANA_URL:-http://localhost:5173}
URL=${URL%/}
K3S_VERSION=${ADUANA_K8S_VERSION:-v1.35.12+k3s1}
CPUS=${ADUANA_CLUSTER_CPUS:-4}
MEMORY=${ADUANA_CLUSTER_MEMORY:-6GiB}
GATEWAY_PORT=${ADUANA_GATEWAY_PORT:-}
REGISTRY_PORT=${ADUANA_REGISTRY_PORT:-5001}
CLICKHOUSE_PORT=${ADUANA_CLICKHOUSE_PORT:-8123}

MIN_LIMA=2.0.0
DISK=40GiB # Grows as it fills, so this is a limit and not what the VM takes.
# The GatewayClass and the ClusterIssuer.
GATEWAY_CLASS=aduana-dev
# Names under this resolve to 127.0.0.1 in public DNS, so app links open without /etc/hosts.
BASE_DOMAIN="${NAME#aduana-}.127-0-0-1.sslip.io"
# The host, as the VM and its pods see it. Lima calls it host.lima.internal; the VM also
# knows it by Docker's name, which the backend's container and .env already use, so the
# agent, the registry and ClickHouse have one address everywhere.
HOST_ALIAS=host.docker.internal
# One registry serves every local cluster, in Docker and outside them, so its images
# outlive a VM. Another port gets a registry of its own, which keeps a throwaway check
# away from this one. macOS keeps port 5000 for AirPlay.
# Where macOS keeps Rosetta for Linux VMs, once Rosetta is installed.
ROSETTA=/Library/Apple/usr/libexec/oah/RosettaLinux/rosetta
REGISTRY_IMAGE=registry:2.8.3
REGISTRY_NAME=aduana-registry
[ "$REGISTRY_PORT" = 5001 ] || REGISTRY_NAME="aduana-registry-$REGISTRY_PORT"
REGISTRY_ADDRESS="$HOST_ALIAS:$REGISTRY_PORT"
REGISTRY_USER=aduana
REGISTRY_PASSWORD="" # Made when the registry is created, and kept in its container.
# Only makes the registry's htpasswd line. The registry takes bcrypt, which a host may
# have no tool to make.
HTPASSWD_IMAGE=httpd:2.4.72-alpine
# Compose's ClickHouse and its login (docker-compose.yml). Each cluster gets a database and
# two logins of its own there.
CLICKHOUSE_LOGIN=aduana:aduana_dev
CLICKHOUSE_DATABASE="aduana_$(printf '%s' "${NAME#aduana-}" | tr - _)"
PODINFO_IMAGE=ghcr.io/stefanprodan/podinfo:7.1.0
VALKEY_IMAGE=docker.io/valkey/valkey:9.1.5-alpine
EXAMPLE_PROJECT=Example

API_PORT=""
VM_DIR=""
TMP=""
CSRF=""
CLUSTER_ID=""
CLUSTER_CONNECTED=false
CLUSTER_SEEN=""
CLUSTER_DOMAIN=""
BUILDS_TO=""

say() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# vm_sh <command...>: runs as root in the VM, with this shell's stdin.
vm_sh() { limactl shell --workdir / "$NAME" sudo "$@"; }
# in_vm <command...>: the same without stdin.
in_vm() { vm_sh "$@" </dev/null; }
k() { in_vm k3s kubectl "$@"; }
# apply: applies the manifest on stdin.
apply() { vm_sh k3s kubectl apply -f - >/dev/null; }

# retry <seconds> <command...>: until it succeeds.
retry() {
  local deadline=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep 2
  done
}

hex() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }
vm_exists() { limactl list -q 2>/dev/null | grep -qxF "$NAME"; }
vm_running() { [ "$(limactl list --format '{{.Status}}' "$NAME" 2>/dev/null)" = Running ]; }
port_in_use() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# at_least <a> <b>: a >= b, for plain x.y.z versions.
at_least() { [ "$(printf '%s\n%s\n' "$1" "$2" | sort -t. -k1,1n -k2,2n -k3,3n | head -1)" = "$2" ]; }

require_lima() {
  local version
  [[ $NAME =~ ^[a-z][a-z0-9-]*$ ]] || die "ADUANA_CLUSTER_NAME must be lower-case letters, digits and dashes, got \"$NAME\""
  command -v curl >/dev/null || die "curl is required"
  command -v limactl >/dev/null || die "Lima is required. Install it (on macOS: brew install lima), then run this again"
  version=$(limactl --version | sed -nE 's/.* v?([0-9]+\.[0-9]+\.[0-9]+).*/\1/p')
  [ -z "$version" ] || at_least "$version" "$MIN_LIMA" || die "Lima $MIN_LIMA or later is required, and this is $version"
}

# --- The VM -----------------------------------------------------------------------------

# choose_ports: the host ports of a new VM. Port 443 keeps the links aduana shows for apps
# working, as they carry no port.
choose_ports() {
  local p first=0
  if [ -n "$GATEWAY_PORT" ]; then
    [[ $GATEWAY_PORT =~ ^[0-9]+$ ]] || die "ADUANA_GATEWAY_PORT must be a port, got \"$GATEWAY_PORT\""
    ! port_in_use "$GATEWAY_PORT" || die "port $GATEWAY_PORT is in use. Set ADUANA_GATEWAY_PORT to a free one"
  else
    if [ "$(uname -s)" = Linux ] && [ "$(id -u)" != 0 ]; then
      first=$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start 2>/dev/null || echo 1024)
    fi
    for p in 443 8443 9443; do
      if [ "$p" -ge "$first" ] && ! port_in_use "$p"; then GATEWAY_PORT=$p; break; fi
    done
    [ -n "$GATEWAY_PORT" ] || die "ports 443, 8443 and 9443 are in use. Set ADUANA_GATEWAY_PORT to a free one"
  fi
  for p in 6443 6444 6445 6446 6447 6448; do
    if ! port_in_use "$p"; then API_PORT=$p; break; fi
  done
  [ -n "$API_PORT" ] || die "ports 6443 to 6448 are in use, and the Kubernetes API needs one"
}

# host_cas: the CAs this machine trusts beyond the usual ones, in PEM. Without them,
# downloads in the VM fail behind a proxy that inspects TLS.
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

create_vm() {
  local try
  {
    cat <<EOF
minimumLimaVersion: $MIN_LIMA
base: ["template:_images/ubuntu-24.04"]
cpus: $CPUS
memory: "$MEMORY"
disk: "$DISK"
mounts: []
containerd: {system: false, user: false}
hostResolver:
  hosts: {$HOST_ALIAS: host.lima.internal}
EOF
    # On Apple silicon the VM is arm64, and an image built only for Intel processors fails
    # in it with "exec format error". Rosetta runs those. Lima installs Rosetta itself when
    # it's missing, which can wait for an answer nobody sees, so this is only for a Mac
    # that has it.
    if rosetta_ready; then
      printf 'vmType: vz\nvmOpts:\n  vz:\n    rosetta: {enabled: true, binfmt: true}\n'
    fi
    # Written into the VM's configuration, as Lima reads it again at every start.
    if [ -s "$TMP/cas.pem" ]; then
      printf 'caCerts:\n  certs:\n'
      awk '/BEGIN CERT/ {print "    - |"; on = 1} on {print "      " $0} /END CERT/ {on = 0}' "$TMP/cas.pem"
    fi
    # Lima listens on 127.0.0.1. For ports below 1024 on macOS it has to listen on every
    # address, and refuses everyone but this machine. The last rule keeps the VM's other
    # ports off the host.
    cat <<EOF
portForwards:
  - {hostPort: $GATEWAY_PORT, guestPort: 443, static: true}
  - {hostPort: $API_PORT, guestPort: 6443, static: true}
  - {guestIP: 0.0.0.0, guestIPMustBeZero: false, guestPortRange: [1, 65535], ignore: true}
EOF
  } >"$TMP/$NAME.yaml"
  # Lima waits forever on a download that stops halfway, so try again when it does.
  for try in 1 2 3; do
    if create_or_stall; then return; fi
    limactl delete --force "$NAME" </dev/null >/dev/null 2>&1 || true
    [ "$try" = 3 ] || warn "creating the VM failed or stopped halfway. Trying again"
  done
  tail -5 "$TMP/create.log" >&2
  die "the VM $NAME couldn't be created"
}

# create_or_stall: gives up when Lima's cache hasn't grown for two minutes.
create_or_stall() {
  local pid size last="" since=$SECONDS cache="${XDG_CACHE_HOME:-$HOME/.cache}/lima"
  [ "$(uname -s)" != Darwin ] || cache="$HOME/Library/Caches/lima"
  limactl create --tty=false --name="$NAME" "$TMP/$NAME.yaml" </dev/null >"$TMP/create.log" 2>&1 &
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

# ensure_vm: creates the VM when it's missing, and starts it when it's stopped.
ensure_vm() {
  if ! vm_exists; then
    choose_ports
    say "Creating the VM $NAME ($CPUS CPUs, $MEMORY of memory). The first time, this downloads Ubuntu (600 MB)"
    host_cas >"$TMP/cas.pem"
    if [ "$(uname -sm)" = "Darwin arm64" ] && ! rosetta_ready; then
      warn "Rosetta isn't installed, so images built only for Intel processors won't run in this VM. To run them, install it with: softwareupdate --install-rosetta, then delete the VM and run this again"
    fi
    create_vm
  fi
  if ! vm_running; then
    say "Starting the VM $NAME"
    limactl start --tty=false "$NAME" </dev/null >"$TMP/start.log" 2>&1 ||
      { tail -5 "$TMP/start.log" >&2; die "the VM $NAME didn't start"; }
  fi
  read_vm
}

# read_vm: where the VM's files are, and the host ports it was created with.
read_vm() {
  VM_DIR=$(limactl list --format '{{.Dir}}' "$NAME")
  GATEWAY_PORT=$(sed -nE 's/.*hostPort: ([0-9]+), guestPort: 443,.*/\1/p' "$VM_DIR/lima.yaml")
  API_PORT=$(sed -nE 's/.*hostPort: ([0-9]+), guestPort: 6443,.*/\1/p' "$VM_DIR/lima.yaml")
  [ -n "$GATEWAY_PORT" ] && [ -n "$API_PORT" ] ||
    die "the VM $NAME wasn't created by this script. Delete it (limactl delete --force $NAME), or set ADUANA_CLUSTER_NAME to another name"
}

# k3s runs as a systemd service, so it starts with the VM. Flannel with k3s's own network
# policy controller enforces NetworkPolicy, and metrics-server and a StorageClass come with it.
install_k3s() {
  vm_sh sh -s >"$TMP/k3s.log" 2>&1 <<EOF || { tail -5 "$TMP/k3s.log" >&2; die "Kubernetes couldn't be installed in the VM"; }
set -e
# For kubectl in a login shell, without sudo. Only this VM's own user is in here.
echo 'export KUBECONFIG=/etc/rancher/k3s/k3s.yaml' >/etc/profile.d/kubeconfig.sh
curl -sfL https://get.k3s.io -o /tmp/install-k3s.sh
# The local registry speaks plain HTTP, which containerd refuses unless told.
mkdir -p /etc/rancher/k3s
cat >/etc/rancher/k3s/registries.yaml <<'YAML'
mirrors: {"$HOST_ALIAS:$REGISTRY_PORT": {endpoint: ["http://$HOST_ALIAS:$REGISTRY_PORT"]}}
YAML
INSTALL_K3S_VERSION='$K3S_VERSION' INSTALL_K3S_EXEC='server --disable traefik --write-kubeconfig-mode 644' sh /tmp/install-k3s.sh
EOF
}

# Helm runs in a pod, which has a CA bundle of its own: give it the VM's.
share_cas() {
  in_vm sh -c 'k3s kubectl -n kube-system create configmap host-cas \
    --from-file=ca-bundle.crt=/etc/ssl/certs/ca-certificates.crt --dry-run=client -o yaml |
    k3s kubectl apply -f -' >/dev/null
}

# Kubernetes installs these charts itself, so the host needs no Helm.
install_prerequisites() {
  local version envoy_gateway=v1.10.0 cert_manager=v1.21.3
  # cert-manager v1.21 supports Kubernetes 1.33 and later, and Envoy Gateway v1.10 1.34 and
  # later. Older clusters get the newest releases that still list them as supported. This
  # reads what the VM runs, as ADUANA_K8S_VERSION is only used when it's created.
  version=$(k get --raw /version | sed -nE 's/.*"gitVersion": *"([^"]+)".*/\1/p')
  case $version in
    v1.30.* | v1.31.* | v1.32.*) envoy_gateway=v1.6.7 cert_manager=v1.18.6 ;;
  esac
  apply <<EOF
apiVersion: helm.cattle.io/v1
kind: HelmChart
metadata: {name: envoy-gateway, namespace: kube-system}
spec:
  chart: oci://docker.io/envoyproxy/gateway-helm
  repoCAConfigMap: {name: host-cas}
  version: $envoy_gateway
  targetNamespace: envoy-gateway-system
  createNamespace: true
---
apiVersion: helm.cattle.io/v1
kind: HelmChart
metadata: {name: cert-manager, namespace: kube-system}
spec:
  chart: oci://quay.io/jetstack/charts/cert-manager
  repoCAConfigMap: {name: host-cas}
  version: $cert_manager
  targetNamespace: cert-manager
  createNamespace: true
  valuesContent: |
    crds: {enabled: true}
    config: {enableGatewayAPI: true}
EOF
}

apply_gateway_class() {
  apply <<EOF
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata: {name: $GATEWAY_CLASS}
spec: {controllerName: gateway.envoyproxy.io/gatewayclass-controller}
---
# Real clusters use a DNS-01 issuer. Self-signed works without a public domain.
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata: {name: $GATEWAY_CLASS}
spec: {selfSigned: {}}
EOF
}

# write_kubeconfig: for kubectl and other tools on the host. Lima's own k3s template keeps
# it in the same place.
write_kubeconfig() {
  local file="$VM_DIR/copied-from-guest/kubeconfig.yaml"
  mkdir -p "${file%/*}"
  (umask 077 && in_vm cat /etc/rancher/k3s/k3s.yaml |
    sed -e "s|https://127.0.0.1:6443|https://127.0.0.1:$API_PORT|" -e "s/: default\$/: $NAME/" >"$file")
  printf '%s' "$file"
}

# --- aduana's API -----------------------------------------------------------------------

web() { curl -sS -m 30 --noproxy '*' -b "$TMP/cookies" -c "$TMP/cookies" "$@"; }

# api <method> <path> [body file]
api() {
  local args=(-X "$1" -H "X-CSRF-Token: $CSRF" -w '\n%{http_code}') out code
  [ $# -lt 3 ] || args+=(-H 'Content-Type: application/json' --data-binary "@$3")
  out=$(web "${args[@]}" "$URL/api/v1$2") || return 1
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

# sign_in: through Dex, as its development admin. The sign-in page is wherever aduana
# sends the browser, so this works with a tunnel's addresses too.
sign_in() {
  local form
  rm -f "$TMP/cookies"
  form=$(web -L -o /dev/null -w '%{url_effective}' "$URL/api/v1/auth/oidc/start") || return 1
  web -L -o /dev/null --data-urlencode login=admin --data-urlencode password=admin "$form" || return 1
  CSRF=$(web "$URL/api/v1/auth/me" | sed -nE 's/.*"csrfToken":"([^"]+)".*/\1/p')
  [ -n "$CSRF" ]
}

require_aduana() {
  web -f -o /dev/null "$URL/api/v1/auth/config" 2>/dev/null ||
    die "aduana doesn't answer at $URL. Start it with make watch, or set ADUANA_URL to where it runs"
  retry 30 sign_in || die "signing in to aduana at $URL as admin failed. This needs the development sign-in server (Dex) that make watch runs"
}

# cluster_state: reads this cluster's entry in aduana into CLUSTER_ID, CLUSTER_CONNECTED,
# CLUSTER_SEEN, when its agent was last heard from, and CLUSTER_DOMAIN, its default domain.
# CLUSTER_ID is empty when aduana doesn't have it.
cluster_state() {
  local out rest
  CLUSTER_ID="" CLUSTER_CONNECTED=false CLUSTER_SEEN="" CLUSTER_DOMAIN=""
  out=$(api GET /clusters) || { printf '%s\n' "$out" >&2; return 1; }
  CLUSTER_ID=$(printf '%s' "$out" | sed -nE "s/.*\"id\":\"([0-9a-f-]{36})\",\"name\":\"$NAME\",\"role\":.*/\1/p")
  [ -n "$CLUSTER_ID" ] || return 0
  # The fields that follow this cluster's ID are its own.
  rest=${out#*"\"id\":\"$CLUSTER_ID\""}
  case ${rest#*'"connected":'} in true*) CLUSTER_CONNECTED=true ;; esac
  CLUSTER_SEEN=${rest#*'"lastSeenAt":'}
  CLUSTER_SEEN=${CLUSTER_SEEN%%,*}
  rest=${rest%%'","isDefault":true'*}
  rest=${rest##*'"domain":"'}
  if [[ $rest =~ ^[a-z0-9.-]+$ ]]; then CLUSTER_DOMAIN=$rest; fi
}

# agent_connected <last seen>: aduana heard from the agent since then. It counts an agent
# as connected for a while after it's gone, so that alone doesn't tell that a new one runs.
agent_connected() { cluster_state && [ "$CLUSTER_CONNECTED" = true ] && [ "$CLUSTER_SEEN" != "$1" ]; }

agent_gone() { cluster_state && [ "$CLUSTER_CONNECTED" = false ]; }

gateway_answers() {
  curl -sk -m 5 --noproxy '*' -o /dev/null --resolve "check.$CLUSTER_DOMAIN:$GATEWAY_PORT:127.0.0.1" "https://check.$CLUSTER_DOMAIN:$GATEWAY_PORT/"
}

# save_manifest: writes the agent's manifest from aduana's answer on stdin to a file.
save_manifest() {
  # kubectl decodes the JSON string, so the host needs no JSON tool.
  sed -nE 's/.*"(installManifest|manifest)":("([^"\\]|\\.)*").*/{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"x"},"data":{"m":\2}}/p' |
    vm_sh k3s kubectl create --dry-run=client -f - -o 'jsonpath={.data.m}' >"$TMP/agent.yaml"
  [ -s "$TMP/agent.yaml" ] || die "aduana's answer had no install manifest"
}

# load_agent: builds the agent image the manifest names and loads it into the VM. An image
# with a registry in its name is one aduana was told to use, and the cluster pulls it.
load_agent() {
  local image
  image=$(sed -nE 's/^ +image: ([^ ]+)$/\1/p' "$TMP/agent.yaml" | head -1)
  [ -n "$image" ] || die "the agent's manifest names no image"
  case $image in
    */*) say "aduana is set to run the agent from $image, so the cluster pulls it and nothing is built"; return ;;
  esac
  docker info >/dev/null 2>&1 || die "Docker isn't running, and it builds the agent image"
  say "Building the agent image $image and loading it into the VM"
  docker build -q -f agent/Dockerfile -t "$image" . >/dev/null || die "the agent image couldn't be built. Run: docker build -f agent/Dockerfile ."
  docker save "$image" | vm_sh k3s ctr images import - >/dev/null || die "the agent image couldn't be loaded into the VM"
}

# connect: gives this cluster an agent that aduana knows. The agent keeps its identity in
# the cluster, so a VM that is already connected only gets the new image.
connect() {
  local out mine seen update=0
  cluster_state || die "aduana didn't list its clusters"
  mine=$(k -n aduana-system get secret aduana-agent-identity --ignore-not-found -o 'go-template={{.data.clusterId | base64decode}}' 2>/dev/null) || mine=""
  if [ -n "$CLUSTER_ID" ] && [ "$mine" = "$CLUSTER_ID" ]; then
    update=1
    out=$(api GET "/clusters/$CLUSTER_ID/upgrade") || die "aduana didn't give the agent's manifest: $out"
  elif [ -n "$CLUSTER_ID" ]; then
    if [ "$CLUSTER_CONNECTED" = true ]; then
      # aduana counts an agent as connected for a minute and a half after it was last heard
      # from, which covers the agent of a VM that was just deleted.
      say "aduana already has a cluster named $NAME. Waiting to see that its agent is gone"
      retry 120 agent_gone ||
        die "aduana already has a cluster named $NAME, and another cluster is connected as it. Delete it in aduana, or set ADUANA_CLUSTER_NAME to another name"
    fi
    say "aduana already has a cluster named $NAME that isn't connected. This VM takes its place"
    out=$(api POST "/clusters/$CLUSTER_ID/reenroll") || die "aduana didn't give a new install manifest: $out"
  else
    say "Registering the cluster $NAME in aduana"
    cat >"$TMP/cluster.json" <<EOF
{"name":"$NAME","baseDomain":"$BASE_DOMAIN","gatewayClass":"$GATEWAY_CLASS",
 "gatewayNamespace":"envoy-gateway-system","clusterIssuer":"$GATEWAY_CLASS"}
EOF
    out=$(api POST /clusters "$TMP/cluster.json") || die "registering the cluster failed: $out"
  fi
  printf '%s' "$out" | save_manifest
  load_agent
  cluster_state || die "aduana didn't list its clusters"
  seen=$CLUSTER_SEEN
  apply <"$TMP/agent.yaml"
  # The image keeps its name, so only a restart makes the pods run the new one.
  [ "$update" = 0 ] || k -n aduana-system rollout restart deploy/aduana-agent >/dev/null
  say "Waiting for the agent to connect"
  retry 300 k -n aduana-system rollout status deploy/aduana-agent --timeout=5s || agent_failed "the agent didn't start in 5 minutes"
  retry 300 agent_connected "$seen" || agent_failed "the agent didn't connect in 5 minutes"
}

agent_failed() {
  die "$1. See: limactl shell --workdir / $NAME kubectl -n aduana-system logs deploy/aduana-agent"
}

# --- Builds and observability -----------------------------------------------------------

registry_answers() {
  # The login goes in a file, out of `ps`.
  (umask 077 && printf 'user = "%s:%s"\n' "$REGISTRY_USER" "$REGISTRY_PASSWORD" >"$TMP/registry")
  curl -fsS -m 5 --noproxy '*' -K "$TMP/registry" -o /dev/null "http://127.0.0.1:$REGISTRY_PORT/v2/"
}

# read_registry_password: the password of the registry that is there. Fails when there is
# no registry, or one from before each machine had a password of its own.
read_registry_password() {
  REGISTRY_PASSWORD=$(docker cp "$REGISTRY_NAME:/auth/password" - 2>/dev/null | tar -xOf - 2>/dev/null) &&
    [ -n "$REGISTRY_PASSWORD" ]
}

# create_registry: with a new password. It listens on 127.0.0.1 only, which the VM reaches
# as HOST_ALIAS.
create_registry() {
  say "Creating the image registry $REGISTRY_NAME on port $REGISTRY_PORT"
  REGISTRY_PASSWORD=$(hex 24)
  (
    umask 077
    mkdir -p "$TMP/auth" &&
      printf '%s' "$REGISTRY_PASSWORD" >"$TMP/auth/password" &&
      printf '%s\n' "$REGISTRY_PASSWORD" |
      docker run --rm -i --entrypoint htpasswd "$HTPASSWD_IMAGE" -niB "$REGISTRY_USER" >"$TMP/auth/htpasswd"
  ) || return 1
  docker volume create "$REGISTRY_NAME" >/dev/null || return 1
  docker create --name "$REGISTRY_NAME" --restart unless-stopped -p "127.0.0.1:$REGISTRY_PORT:5000" \
    -v "$REGISTRY_NAME:/var/lib/registry" \
    -e REGISTRY_AUTH=htpasswd -e REGISTRY_AUTH_HTPASSWD_REALM=aduana -e REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd \
    "$REGISTRY_IMAGE" >/dev/null || return 1
  docker cp "$TMP/auth" "$REGISTRY_NAME:/auth" >/dev/null # Becomes /auth/htpasswd and /auth/password
}

# ensure_registry: runs the registry, creating it the first time. One without a password
# file is replaced. Its images stay, as they are in the volume.
ensure_registry() {
  docker info >/dev/null 2>&1 || { warn "Docker isn't running"; return 1; }
  if ! read_registry_password; then
    if docker inspect "$REGISTRY_NAME" >/dev/null 2>&1; then
      say "Replacing the image registry $REGISTRY_NAME with one that has its own password. Its images are kept"
      docker rm -f "$REGISTRY_NAME" >/dev/null || return 1
    fi
    create_registry || return 1
  fi
  docker start "$REGISTRY_NAME" >/dev/null || return 1
  retry 30 registry_answers || { warn "the registry doesn't answer on port $REGISTRY_PORT"; return 1; }
}

# connect_registry: the cluster's builds push to the registry, and its nodes pull from it.
# aduana, the builds and the nodes all have to know it by the same address. A cluster that
# already pushes somewhere is left alone. BUILDS_TO is where it pushes in the end.
connect_registry() {
  local out sources source="" name=""
  ensure_registry || return 1
  # aduana may already have this registry, with the password of one it replaced, so save
  # the current one.
  sources=$(api GET /registry-sources) || { printf '%s\n' "$sources" >&2; return 1; }
  local mine="\"id\":\"([0-9a-f-]{36})\",\"name\":\"([^\"]*)\",\"provider\":\"generic\",\"address\":\"$REGISTRY_ADDRESS\",\"username\":\"$REGISTRY_USER\""
  if [[ $sources =~ $mine ]]; then
    source=${BASH_REMATCH[1]} name=${BASH_REMATCH[2]}
  fi
  cat >"$TMP/source.json" <<EOF
{"name":"${name:-Local registry}","provider":"generic","address":"$REGISTRY_ADDRESS",
 "username":"$REGISTRY_USER","secret":"$REGISTRY_PASSWORD","insecure":true}
EOF
  [ -z "$source" ] || send PUT "/registry-sources/$source" "$TMP/source.json" || return 1
  out=$(api GET /registries) || { printf '%s\n' "$out" >&2; return 1; }
  case $out in
    *"\"clusterId\":\"$CLUSTER_ID\""*)
      out=${out#*"\"clusterId\":\"$CLUSTER_ID\""}
      out=${out#*'"host":"'}
      BUILDS_TO=${out%%'"'*}
      return 0 ;;
  esac
  [ -n "$source" ] || source=$(new_id /registry-sources "$TMP/source.json") || return 1
  printf '{"sourceId":"%s"}' "$source" >"$TMP/cluster-registry.json"
  send PUT "/clusters/$CLUSTER_ID/registry" "$TMP/cluster-registry.json" || return 1
  BUILDS_TO=$REGISTRY_ADDRESS
}

# clickhouse_sql: runs the statement on stdin. The login goes in a file, out of `ps`.
clickhouse_sql() {
  printf 'user = "%s"\n' "$CLICKHOUSE_LOGIN" >"$TMP/clickhouse"
  curl -fsS -m 20 --noproxy '*' -K "$TMP/clickhouse" --data-binary @- "http://127.0.0.1:$CLICKHOUSE_PORT/"
}

# observed: the cluster already writes what it observes somewhere.
observed() {
  local out rest
  out=$(api GET /clusters) || return 1
  # This cluster's own settings: what lies between its ID and the field after them.
  rest=${out#*"\"id\":\"$CLUSTER_ID\""}
  rest=${rest%%'"telemetryPasswords"'*}
  case $rest in *'"telemetry":{"enabled":true,"store":{"address":"http'*) return 0 ;; esac
  return 1
}

# enable_observability: gives the cluster a database and two logins of its own in
# ClickHouse, and turns observability on with them. A cluster that has it on is left alone.
# Run again, it replaces logins that an unfinished run left.
enable_observability() {
  local db=$CLICKHOUSE_DATABASE write_pw read_pw sql
  ! observed || return 0
  curl -fsS -m 5 --noproxy '*' -o /dev/null "http://127.0.0.1:$CLICKHOUSE_PORT/ping" 2>/dev/null ||
    { warn "ClickHouse doesn't answer on port $CLICKHOUSE_PORT. make watch and make deps start it"; return 1; }
  write_pw=$(hex 16) read_pw=$(hex 16)
  for sql in \
    "CREATE DATABASE IF NOT EXISTS $db" \
    "CREATE USER OR REPLACE ${db}_writer IDENTIFIED BY '$write_pw'" \
    "GRANT CREATE DATABASE, CREATE TABLE, CREATE VIEW, SHOW, SELECT, INSERT ON $db.* TO ${db}_writer" \
    "CREATE USER OR REPLACE ${db}_reader IDENTIFIED BY '$read_pw' SETTINGS readonly = 1" \
    "GRANT SELECT ON $db.* TO ${db}_reader"; do
    printf '%s' "$sql" | clickhouse_sql >/dev/null || return 1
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
  send PUT "/clusters/$CLUSTER_ID/telemetry" "$TMP/telemetry.json"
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

# create_example: visitor -> web -> api -> cache, with web on a public address. It is the
# project the quick install creates (docs/public/quick-install.sh). Every step returns on
# failure by itself, as `set -e` is off in a function called with ||.
create_example() {
  local project web api_app cache visitor
  printf '{"name":"%s"}' "$EXAMPLE_PROJECT" >"$TMP/project.json"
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

  echo '{"message":"Example from make app-examples"}' >"$TMP/deploy.json"
  send POST "$EXAMPLE_PATH/deploy" "$TMP/deploy.json"
}

# Through every app: web calls api, which writes to cache.
example_answers() {
  curl -fsk -m 5 --noproxy '*' --resolve "$EXAMPLE_HOST:$GATEWAY_PORT:127.0.0.1" -d hello "https://$EXAMPLE_HOST:$GATEWAY_PORT/echo" |
    grep -q '"status": *202'
}

# --- Commands ---------------------------------------------------------------------------

# app_url <name>: where an app of this cluster is served.
app_url() {
  local url="https://$1.$CLUSTER_DOMAIN"
  [ "$GATEWAY_PORT" = 443 ] || url="$url:$GATEWAY_PORT"
  printf '%s' "$url"
}

cmd_up() {
  local kubeconfig builds observability
  # Before anything slow, so a stack that isn't running is reported at once.
  require_aduana
  ensure_vm
  if ! in_vm test -x /usr/local/bin/k3s; then
    say "Installing Kubernetes $K3S_VERSION, Envoy Gateway and cert-manager"
    install_k3s
  fi
  retry 180 k get crd helmcharts.helm.cattle.io ||
    die "Kubernetes didn't start in the VM. See: limactl shell --workdir / $NAME sudo journalctl -u k3s"
  share_cas
  install_prerequisites
  retry 600 k -n envoy-gateway-system rollout status deploy/envoy-gateway --timeout=5s || die "Envoy Gateway didn't start in 10 minutes"
  retry 600 k -n cert-manager rollout status deploy/cert-manager-webhook --timeout=5s || die "cert-manager didn't start in 10 minutes"
  retry 60 k get crd gatewayclasses.gateway.networking.k8s.io clusterissuers.cert-manager.io || die "the Gateway API or cert-manager types are missing"
  apply_gateway_class

  connect
  [ -n "$CLUSTER_DOMAIN" ] || die "the cluster $NAME has no default domain in aduana. Give it one on Clusters"
  # The cluster works without these two, so a problem with them doesn't fail the setup.
  if connect_registry; then
    builds="push to the registry $BUILDS_TO"
    [ "$BUILDS_TO" != "$REGISTRY_ADDRESS" ] || builds="$builds (localhost:$REGISTRY_PORT from this machine)"
  else
    warn "the image registry couldn't be set up, so apps can't be built from a repo yet. Run this again, or set one on Clusters"
    builds="not set up: see the warning above"
  fi
  observability="on, in aduana's Observability view"
  if ! enable_observability; then
    warn "observability couldn't be turned on. Run this again, or turn it on on Clusters"
    observability="not set up: see the warning above"
  fi
  say "Waiting for the gateway"
  retry 300 gateway_answers || die "the gateway doesn't answer on port $GATEWAY_PORT. Open Clusters in aduana to see why"
  kubeconfig=$(write_kubeconfig)

  cat <<EOF

The cluster $NAME is connected to aduana.

  aduana      $URL   (see it on Clusters)
  Your apps   $(app_url '<name>')   (self-signed certificate)
  Builds      $builds
  Observing   $observability
  kubectl     export KUBECONFIG="$kubeconfig"
              or, without kubectl on this machine: limactl shell --workdir / $NAME kubectl get pods -A
  Example     make app-examples deploys an example project
  Stop it     limactl stop $NAME   (make cluster-example starts it again)
EOF
  if [ "$GATEWAY_PORT" != 443 ]; then
    warn "aduana's links to your apps have no port. Add :$GATEWAY_PORT to them."
  fi
}

cmd_example() {
  local out EXAMPLE_HOST EXAMPLE_PATH="" EXAMPLE_ENV=""
  { vm_exists && vm_running; } || die "the cluster $NAME isn't running. Run make cluster-example first"
  read_vm
  require_aduana
  cluster_state || die "aduana didn't list its clusters"
  [ "$CLUSTER_CONNECTED" = true ] || die "the cluster $NAME isn't connected to aduana. Run make cluster-example first"
  [ -n "$CLUSTER_DOMAIN" ] || die "the cluster $NAME has no default domain in aduana. Give it one on Clusters"
  EXAMPLE_HOST="example.$CLUSTER_DOMAIN"
  out=$(api GET /projects) || die "aduana didn't list its projects: $out"
  case $out in
    *"\"name\":\"$EXAMPLE_PROJECT\""*)
      say "aduana already has a project named $EXAMPLE_PROJECT. Delete it there to create it again"
      return ;;
  esac

  say "Deploying the example project"
  create_example || die "the example project couldn't be set up. Open the project $EXAMPLE_PROJECT in aduana to see how far it got"
  say "Waiting for it to answer (the images take a minute or two to download)"
  retry 300 example_answers || warn "the example doesn't answer yet. Open the project $EXAMPLE_PROJECT in aduana to see why"
  cat <<EOF

The project $EXAMPLE_PROJECT is deployed to $NAME: web, api, cache and visitor.

  aduana      $URL
  Example     $(app_url example)   (self-signed certificate)
EOF
}

cmd_delete() {
  if ! vm_exists; then say "There is no VM named $NAME"; return; fi
  limactl delete --force "$NAME" </dev/null >/dev/null 2>&1 || die "the VM couldn't be removed. Try: limactl delete --force $NAME"
  say "Removed the VM $NAME. aduana still lists the cluster: make cluster-example connects a new VM as it, or delete it on Clusters"
}

main() {
  case ${1:-} in
    up | example | delete) ;;
    *) die "usage: cluster.sh up | example | delete" ;;
  esac
  require_lima
  # The agent image is built from the repository's root.
  cd "$(dirname "$0")/../.."
  TMP=$(mktemp -d)
  trap 'rm -rf "$TMP"' EXIT
  "cmd_$1"
}

main "$@"
