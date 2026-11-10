#!/bin/sh
# Creates a local cluster shaped like a real target: Gateway API, a controller, and
# cert-manager. Stands in for a cluster that already exists; aduana never creates clusters.
set -eu

NAME="${ADUANA_KIND_NAME:-aduana-dev}"
NODE_IMAGE="${ADUANA_KIND_IMAGE:-kindest/node:v1.33.1}"

if ! kind get clusters | grep -qx "$NAME"; then
  kind create cluster --name "$NAME" --image "$NODE_IMAGE" --wait 120s
fi
kubectl config use-context "kind-$NAME"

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
