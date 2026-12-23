#!/bin/sh
if go build -o /tmp/aduana-backend ./cmd/aduana-backend; then
  exec /tmp/aduana-backend
fi
# Stay up on a compile error, so the next saved file restarts this container.
echo "Build failed. Waiting for the next change."
exec sleep infinity
