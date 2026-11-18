#!/bin/sh
# Creates a local cluster shaped like a real target: Gateway API, a controller, and
# cert-manager. Stands in for a cluster that already exists; aduana never creates clusters.
set -eu

NAME="${ADUANA_CLUSTER_NAME:-aduana-dev}"
K8S_VERSION="${ADUANA_K8S_VERSION:-v1.33.1}"

# Calico enforces NetworkPolicy, which minikube's default CNI does not. containerd keeps
# the node's runtime the same as a typical managed cluster.
# minikube status can exit 0 even when the host is missing, so check the host state itself.
if [ "$(minikube status -p "$NAME" --format '{{.Host}}' 2>/dev/null)" != "Running" ]; then
  minikube start -p "$NAME" --driver=docker --container-runtime=containerd \
    --cni=calico --addons=metrics-server --kubernetes-version="$K8S_VERSION" --wait=all
fi
kubectl config use-context "$NAME"

helm upgrade --install eg oci://docker.io/envoyproxy/gateway-helm --version v1.10.0 \
  --namespace envoy-gateway-system --create-namespace --wait --timeout 5m

helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager --version v1.21.3 \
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
