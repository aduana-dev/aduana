#!/bin/sh
# The OIDC issuer must be the same URL for the browser and the backend, and the browser
# uses localhost:5556. This makes that address reach Dex from inside the container too.
socat TCP-LISTEN:5556,fork,reuseaddr TCP:dex:5556 &

if go build -o /tmp/ek8s-backend ./cmd/ek8s-backend; then
  exec /tmp/ek8s-backend
fi
# Stay up on a compile error, so the next saved file restarts this container.
echo "Build failed. Waiting for the next change."
exec sleep infinity
