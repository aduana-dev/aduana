#!/bin/sh
# Creates a local cluster shaped like a real target: Gateway API, a controller, and
# cert-manager. Stands in for a cluster that already exists; aduana never creates clusters.
set -eu

NAME="${ADUANA_CLUSTER_NAME:-aduana-dev}"
K8S_VERSION="${ADUANA_K8S_VERSION:-v1.33.1}"

# cert-manager v1.21 supports Kubernetes 1.33+ and Envoy Gateway v1.10 officially 1.34+
# (it runs on the default 1.33 here). Older clusters, such as make cluster-min on 1.30, get
# the newest releases that still list them as supported.
case "$K8S_VERSION" in
  v1.30.*|v1.31.*|v1.32.*) EG_VERSION=v1.6.7; CM_VERSION=v1.18.6 ;;
  *) EG_VERSION=v1.10.0; CM_VERSION=v1.21.3 ;;
esac

# Calico enforces NetworkPolicy, which minikube's default CNI does not. containerd keeps
# the node's runtime the same as a typical managed cluster.
# minikube status can exit 0 even when the host is missing, so check the host state itself.
if [ "$(minikube status -p "$NAME" --format '{{.Host}}' 2>/dev/null)" != "Running" ]; then
  minikube start -p "$NAME" --driver=docker --container-runtime=containerd \
    --cpus="${ADUANA_CLUSTER_CPUS:-max}" --memory="${ADUANA_CLUSTER_MEMORY:-max}" \
    --cni=calico --addons=metrics-server --kubernetes-version="$K8S_VERSION" --wait=all
fi
kubectl config use-context "$NAME"

helm upgrade --install eg oci://docker.io/envoyproxy/gateway-helm --version "$EG_VERSION" \
  --namespace envoy-gateway-system --create-namespace --wait --timeout 5m

helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager --version "$CM_VERSION" \
  --namespace cert-manager --create-namespace --wait --timeout 5m \
  --set crds.enabled=true --set config.enableGatewayAPI=true

kubectl apply -f - <<'E'
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: aduana-dev
spec:
  controllerName: gateway.envoyproxy.io/gatewayclass-controller
---
# Real clusters use a DNS-01 issuer. Self-signed works without a public domain.
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: aduana-dev
spec:
  selfSigned: {}
E
echo "Cluster $NAME is ready. Use gateway class and issuer: aduana-dev"
