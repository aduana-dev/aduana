#!/bin/sh
# Runs one password-protected registry for every local cluster, outside them, published on
# the host at port 5001 (macOS keeps 5000 for AirPlay). Clusters reach it as
# host.docker.internal:5001, and their nodes are told to pull from it over plain HTTP.
# On Image registries, add it at host.docker.internal:5001, username aduana, password
# aduana-dev, with plain HTTP on.
#
# ADUANA_CLUSTER_NAMES lists the minikube profiles to set up; ones that aren't running are skipped.
set -eu

CLUSTERS="${ADUANA_CLUSTER_NAMES:-aduana-dev}"
PORT="${ADUANA_REGISTRY_PORT:-5001}"
ADDRESS="host.docker.internal:$PORT"

if docker inspect aduana-registry >/dev/null 2>&1 &&
  ! docker port aduana-registry 5000/tcp 2>/dev/null | grep -q ":$PORT\$"; then
  # Started by an older version of this script, on the clusters' networks and no host port.
  # Its images are carried over.
  echo "Moving aduana-registry onto host port $PORT, with its images"
  dir=$(mktemp -d)
  docker cp aduana-registry:/var/lib/registry "$dir/"
  docker rm -f aduana-registry >/dev/null
  carry="$dir"
fi

if ! docker inspect aduana-registry >/dev/null 2>&1; then
  auth=$(mktemp -d)
  docker run --rm --entrypoint htpasswd httpd:2.4-alpine -Bbn aduana aduana-dev > "$auth/htpasswd"
  docker volume create aduana-registry >/dev/null
  docker create --name aduana-registry --restart unless-stopped -p "$PORT:5000" \
    -v aduana-registry:/var/lib/registry \
    -e REGISTRY_AUTH=htpasswd -e REGISTRY_AUTH_HTPASSWD_REALM=aduana -e REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd \
    registry:2.8.3 >/dev/null
  docker cp "$auth" aduana-registry:/auth # Becomes /auth/htpasswd
  if [ -n "${carry:-}" ]; then
    docker cp "$carry/registry/." aduana-registry:/var/lib/registry/
    rm -rf "$carry"
  fi
  rm -rf "$auth"
  docker start aduana-registry >/dev/null
fi

for CLUSTER in $CLUSTERS; do
  # With the docker driver, the node container is named after the profile.
  if [ "$(docker inspect "$CLUSTER" --format '{{.State.Running}}' 2>/dev/null)" != "true" ]; then
    echo "Skipping $CLUSTER: not running"
    continue
  fi
  docker exec -e ADDRESS="$ADDRESS" "$CLUSTER" sh -c '
    mkdir -p "/etc/containerd/certs.d/$ADDRESS"
    cat > "/etc/containerd/certs.d/$ADDRESS/hosts.toml" <<E
server = "http://$ADDRESS"
[host."http://$ADDRESS"]
  capabilities = ["pull", "resolve"]
E
    if ! grep -q "config_path = \"/etc/containerd/certs.d\"" /etc/containerd/config.toml; then
      if grep -q "config_path = \"\"" /etc/containerd/config.toml; then
        sed -i "s|config_path = \"\"|config_path = \"/etc/containerd/certs.d\"|" /etc/containerd/config.toml
      else
        printf "\n[plugins.\"io.containerd.grpc.v1.cri\".registry]\n  config_path = \"/etc/containerd/certs.d\"\n" >> /etc/containerd/config.toml
      fi
      systemctl restart containerd
    fi
  '
  echo "$CLUSTER pulls from $ADDRESS"
done
echo "Registry ready: $ADDRESS (localhost:$PORT from this machine)"
