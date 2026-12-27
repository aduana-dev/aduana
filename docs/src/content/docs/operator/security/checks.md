---
title: Security checks
description: The security checks that run on every code change to aduana, and the security reviews of its code, with what each one found.
sidebar:
  order: 1
---

aduana is checked for security in two ways. Automated checks run on every pull request and every push to `master` that changes more than docs content, and fail the build when they find a problem. Security reviews read the code by hand, look for flaws the automated checks can't see, and are published here with what they found and how it was fixed.

## On every code change

CI (`.github/workflows/ci.yml`) runs these on every pull request, every push to `master`, and every `v*` tag.

The one exception is a pull request or push that only changes docs content: the pages and images of this site, and the Markdown files at the root of the repository. CI then only builds the docs. The docs' dependencies and configuration aren't part of the exception, because they're built into the `aduana-web` image. A push to `master` is compared with the last push that passed CI, so a docs change can't hide code that failed or was never checked. `v*` tags always run every check.

### Image vulnerability scan

CI builds each image, `aduana-backend`, `aduana-web` and `aduana-agent`, and scans it with Trivy 0.77.0:

```bash
trivy image --severity CRITICAL --ignore-unfixed --exit-code 1 scan/<image>:ci
```

The build fails when an image has a CRITICAL vulnerability that has a fix. On a `v*` tag, no image is published until all three pass. Run the same scan locally with `make scan` before you change a Dockerfile, a base image, `go.mod` or `go.sum`, and before every release tag: new vulnerabilities are published against unchanged images all the time.

The backend and agent images are distroless (`gcr.io/distroless/static:nonroot`), with no shell or package manager. The web image is `nginx-unprivileged` on Alpine, and runs `apk upgrade` when it's built.

A finding is suppressed in `.trivyignore` only when it doesn't affect aduana and there is no fix to take, with the reason next to its ID.

### Access tests on the route table

Every API route is one row in the route table in `backend/internal/api/server.go`, and every request passes through one guard that applies the row's access rule. Tests in `backend/internal/api/routes_test.go` read that table and fail the build when:

- a route doesn't declare who may reach it, or names a permission that doesn't exist (`TestEveryRouteIsProtected`)
- a route that changes data doesn't write an audit entry (`TestEveryMutatingRouteIsAudited`)
- a route is opened to MCP clients without being added to the written-out list in the test, or MCP can reach a route that can't be undone (`TestMCPRoutes`)
- a read-only MCP connection can change anything other than feedback (`TestMCPRoutes`)

### Security defaults of the Helm chart

The Helm chart reads secrets only from a Secret the operator creates. `make chart` renders the chart and fails the build when it accepts a secret as a value, prints one in an error, or renders a Secret of its own. It also fails when the default values leave out a NetworkPolicy for the web, backend or Trivy pods. See [Install with Helm](/docs/operator/deployment/helm/).

### Regression tests for fixed findings

Each finding a security review fixes gets a test that fails if the flaw comes back. The tests are listed in each review below.

## Security reviews

| Date | Scope | Findings | Report |
| --- | --- | --- | --- |
| 2026-12-27 | Language runtimes and automatic rebuilds | 2 Medium, 6 Low, all fixed | [Second review of 2026-12-27](/docs/operator/security/review-2026-12/#second-review-of-2026-12-27-language-runtimes-and-automatic-rebuilds) |
| 2026-12-27 | Building without a Dockerfile and base image updates | 2 High, 3 Medium, 2 Low, all fixed | [Review of 2026-12-27](/docs/operator/security/review-2026-12/#review-of-2026-12-27-buildpacks-and-base-image-updates) |
| 2026-12-17 | Backend source | 1 Medium, 1 Low to Medium, both fixed | [Security review, December 2026](/docs/operator/security/review-2026-12/) |
