#!/bin/sh
# Builds the sample apps in apps/ with buildpacks, runs them, moves them to a newer base image
# and runs them again. It uses the public images aduana uses by default, as they are today, and
# the agent's own code, in a cluster that it creates and deletes. The images change without
# aduana changing, so CI runs this every week.
#
# It needs Docker and Go, about 15 GB of disk, and downloads several gigabytes.
#
#   sh deploy/ci/buildpacks/check.sh          every app
#   sh deploy/ci/buildpacks/check.sh go       one app
set -eu

app=${1:-}
cluster=aduana-samples
port=${ADUANA_CHECK_PORT:-5055}

cd "$(dirname "$0")/../../.."

# To upgrade kind, change its version and checksums, which are in the .sha256sum files on its
# release page, and the node image, which its release notes list.
version=0.33.0
node=kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) platform=linux-amd64 sum=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d ;;
  Linux-aarch64 | Linux-arm64) platform=linux-arm64 sum=20022bee6cfcd5086cb7234d218e3454e6090022f2a8f55d1fa7fcf42c3867a2 ;;
  Darwin-x86_64) platform=darwin-amd64 sum=5a99f26f57246dc9319dd294803313197a0f34d33c525b3ea8b655db5916ece0 ;;
  Darwin-arm64) platform=darwin-arm64 sum=0c8c7dbe5e23594a198b786c4bc13dacc101fa6196b0cb0b23a1ca44e61f4b4f ;;
  *) echo "kind has no build for $(uname -sm)" >&2; exit 1 ;;
esac
kind=$PWD/bin/kind-$version
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
if [ ! -x "$kind" ]; then
  curl -fsSL --retry 3 -o "$tmp/kind" "https://github.com/kubernetes-sigs/kind/releases/download/v$version/kind-$platform"
  if command -v sha256sum > /dev/null; then sha="sha256sum"; else sha="shasum -a 256"; fi
  echo "$sum  $tmp/kind" | $sha -c - > /dev/null
  chmod +x "$tmp/kind"
  mkdir -p bin
  mv "$tmp/kind" "$kind"
fi

if "$kind" get clusters 2> /dev/null | grep -qx "$cluster"; then
  echo "A cluster named $cluster is already there, from a check that is running or was cut off." >&2
  echo "To remove it: $kind delete cluster --name $cluster" >&2
  exit 1
fi
# The kubeconfig is a file of its own, so the current kubectl context stays as it is.
trap '"$kind" delete cluster --name "$cluster" --kubeconfig "$tmp/kubeconfig"; rm -rf "$tmp"' EXIT
trap 'exit 1' INT TERM
"$kind" create cluster --name "$cluster" --image "$node" --kubeconfig "$tmp/kubeconfig" --wait 120s

# The test serves the Git repo and the registry itself. The cluster reaches it at the gateway
# of kind's network or, where Docker runs in a VM, at the name Docker gives the computer.
if [ "$(uname -s)" = Linux ]; then
  host=$(docker network inspect kind --format '{{range .IPAM.Config}}{{println .Gateway}}{{end}}' | grep -E '^[0-9.]+$' | head -n 1)
  listen=$host
else
  host=host.docker.internal
  listen=127.0.0.1
fi
docker exec "$cluster-control-plane" sh -c "mkdir -p '/etc/containerd/certs.d/$host:$port' &&
  printf 'server = \"http://$host:$port\"\n[host.\"http://$host:$port\"]\n  capabilities = [\"pull\", \"resolve\"]\n' > '/etc/containerd/certs.d/$host:$port/hosts.toml'"

cd agent
TMPDIR=$tmp ADUANA_TEST_KUBECONFIG="$tmp/kubeconfig" ADUANA_TEST_SERVER="$host:$port" ADUANA_TEST_LISTEN="$listen:$port" \
  go test ./internal/build -run "^TestSampleApps\$${app:+/^$app\$}" -count=1 -v -timeout 40m -parallel "${ADUANA_CHECK_PARALLEL:-3}"
