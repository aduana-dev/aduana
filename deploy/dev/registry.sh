#!/bin/sh
# Runs a password-protected registry on the minikube network and lets a cluster pull from it.
# Use host aduana-registry:5000, username aduana, password aduana-dev, with plain HTTP on.
set -eu

CLUSTER="${ADUANA_CLUSTER_NAME:-aduana-dev}"
# With the docker driver, the node container and its network are both named after the profile.
NODE="$CLUSTER"

if ! docker inspect aduana-registry >/dev/null 2>&1; then
  dir=$(mktemp -d)
  docker run --rm --entrypoint htpasswd httpd:2.4-alpine -Bbn aduana aduana-dev > "$dir/htpasswd"
  docker run -d --name aduana-registry --restart unless-stopped --network "$CLUSTER" \
    -e REGISTRY_AUTH=htpasswd -e REGISTRY_AUTH_HTPASSWD_REALM=aduana -e REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd \
    registry:2.8.3 >/dev/null
  docker cp "$dir/htpasswd" aduana-registry:/tmp/htpasswd
  docker exec aduana-registry sh -c 'mkdir -p /auth && cp /tmp/htpasswd /auth/htpasswd'
  docker restart aduana-registry >/dev/null
fi

docker exec "$NODE" sh -c '
  mkdir -p /etc/containerd/certs.d/aduana-registry:5000
  cat > /etc/containerd/certs.d/aduana-registry:5000/hosts.toml <<E
server = "http://aduana-registry:5000"
[host."http://aduana-registry:5000"]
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
echo "Registry ready for $CLUSTER: aduana-registry:5000"
