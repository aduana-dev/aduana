#!/bin/sh
# Runs a Go module's tests with coverage and reports the total without generated code.
# Usage: sh deploy/ci/coverage.sh backend|agent
# `make cover` and CI both use it. It fails only when a test fails; there is no minimum.
set -eu

module=${1:?usage: coverage.sh backend|agent}
cd "$(dirname "$0")/../../$module"
mkdir -p coverage

# -coverpkg counts code that another package's tests reach, such as render through the API tests.
go test -coverpkg=./... -coverprofile=coverage/all.out ./...

# The profile names files by import path, so match on that. Without generated files, the
# pattern list is empty and grep -v keeps every line.
prefix=$(go list -m)
{ grep -rlE '^// Code generated .* DO NOT EDIT\.$' --include='*.go' . || true; } |
  sed "s|^\./|$prefix/|; s|\$|:|" > coverage/generated.txt
grep -vFf coverage/generated.txt coverage/all.out > coverage/cover.out

go tool cover -html=coverage/cover.out -o coverage/index.html
total=$(go tool cover -func=coverage/cover.out | awk '/^total:/ { print $NF }')

echo "$module coverage: $total of statements, without generated code"
echo "Line by line: $module/coverage/index.html"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  echo "**$module coverage:** $total of statements, without generated code" >> "$GITHUB_STEP_SUMMARY"
fi
