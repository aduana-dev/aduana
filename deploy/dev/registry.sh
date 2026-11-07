#!/bin/sh
# Runs a password-protected registry on the kind network and lets a cluster pull from it.
# Use host ek8s-registry:5000, username ek8s, password ek8s-dev, with plain HTTP on.
set -eu

CLUSTER="${EK8S_KIND_NAME:-ek8s-dev}"
NODE="$CLUSTER-control-plane"

if ! docker inspect ek8s-registry >/dev/null 2>&1; then
  dir=$(mktemp -d)
  docker run --rm --entrypoint htpasswd httpd:2.4-alpine -Bbn ek8s ek8s-dev > "$dir/htpasswd"
  docker run -d --name ek8s-registry --restart unless-stopped --network kind \
    -e REGISTRY_AUTH=htpasswd -e REGISTRY_AUTH_HTPASSWD_REALM=ek8s -e REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd \
    registry:2.8.3 >/dev/null
  docker cp "$dir/htpasswd" ek8s-registry:/tmp/htpasswd
  docker exec ek8s-registry sh -c 'mkdir -p /auth && cp /tmp/htpasswd /auth/htpasswd'
  docker restart ek8s-registry >/dev/null
fi

docker exec "$NODE" sh -c '
  mkdir -p /etc/containerd/certs.d/ek8s-registry:5000
  cat > /etc/containerd/certs.d/ek8s-registry:5000/hosts.toml <<E
server = "http://ek8s-registry:5000"
[host."http://ek8s-registry:5000"]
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
echo "Registry ready for $CLUSTER: ek8s-registry:5000"
