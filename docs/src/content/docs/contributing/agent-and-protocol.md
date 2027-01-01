---
title: Agent and protocol
description: How to change the protobuf protocol, release a new agent version, and keep older agents working.
sidebar:
  order: 4
---

The agent runs in each cluster and only dials out. It holds a WebSocket to `/api/v1/agent/connect` and speaks protobuf, defined in `proto/agent/v1/agent.proto`. The server side is `backend/internal/api/agent_gateway.go`. The agent side is `agent/cmd/aduana-agent/main.go`. [Agent protocol](/docs/operator/architecture/agent-protocol/) explains the design. This page covers how to change it.

## Change the protocol


`ServerMessage` holds everything the server sends and `AgentMessage` everything the agent sends, each as a `oneof`. To add a message, add it to the right `oneof` with a new field number. To extend one, add a field to its message.

1. Edit `proto/agent/v1/agent.proto`. Never reuse or renumber a field.
2. Regenerate:

   ```bash
   make generate
   ```

   This runs buf v1.75.0 with `protoc-gen-go` v1.36.12 (`proto/buf.gen.yaml`, `paths=source_relative`), which rewrites `proto/agent/v1/agent.pb.go`. It also runs sqlc. Commit the generated file.
3. Handle the message on both sides: the `switch` on `msg.Message` in the agent's `main.go`, and the one in `agent_gateway.go`.

Every cluster runs whatever agent version it was last updated to, so both sides must cope with the other being older:

- An older agent ignores fields it doesn't know, and a `ServerMessage` whose type it doesn't know matches no `case` and is dropped. Say so in the field's comment, as the existing ones do: `Agents before 0.10.0 ignore it.`
- A newer agent may talk to a backend that predates it. Don't make the agent depend on a field the backend might not send.
- If an older agent would silently do the wrong thing, gate the feature in the backend (below) instead of relying on it being ignored.

### Signed payloads

Bundles, builds, base image updates and scans are signed by the backend and verified by the agent before it acts (`agent/internal/bundle/verify.go`). The backend marshals payloads with `proto.MarshalOptions{Deterministic: true}` and signs a SHA-256 over them with a purpose prefix: `aduana-bundle-v1`, `aduana-build-v1`, `aduana-rebase-v1`, `aduana-scan-v1`. Sealed secrets are signed with `aduana-secrets-v1` and the bundle's digest.

A new field inside a signed payload is covered by its signature with no extra work. A new message that makes the agent act needs its own signature and its own check in `bundle`. Give it a new prefix so a signature for one purpose can't authorize another. `TestABundleSignatureCannotAuthorizeABuild` is the model test for that.

## Release a new agent version

The version lives in two places. Bump both in the same change:

| File | Setting |
| --- | --- |
| `agent/cmd/aduana-agent/main.go` | `const version` |
| `backend/internal/config/config.go` | the default for `ADUANA_AGENT_VERSION` |

The agent reports its version in `Hello` when it connects, and the backend stores it on the cluster. The backend's `ADUANA_AGENT_VERSION` is the version it offers. A cluster whose agent reports any other version shows **Update available** on **Clusters** (`Outdated` in `backend/internal/api/clusters.go`), and **Update agent** gives a manifest without a token, so the agent keeps its identity. The manifest also carries the annotation `aduana.io/agent-version`.

If the new version needs more Kubernetes permissions, change the RBAC in `installTemplate` in `backend/internal/api/clusters.go`. The new permissions only arrive when someone applies the updated manifest. Say that in the commit message, as 0.7.0 (PVCs and `nodes/stats`) and 0.9.0 (nodes and metrics) did.

Locally, run `make cluster-example` again. It builds the image, loads it into the cluster and applies the same manifest as **Update agent**.

## Gate features on the agent version

When a feature needs a newer agent, the backend checks the cluster's version with `agentAtLeast(version, minVersion)` in `backend/internal/api/rollouts.go`. An empty or non-numeric version, such as a development build, counts as recent.

Name the minimum as a constant next to the code it guards, and refuse with a message that says what to do. This is the volume check in `backend/internal/api/apps.go`:

```go
// minVolumeAgent is the first agent that grows claims, and releases them when a volume
// ...
const minVolumeAgent = "0.7.0"

if !agentAtLeast(cluster.AgentVersion, minVolumeAgent) {
	return badRequest(fmt.Sprintf("volumes need the cluster agent at version %s or later. Ask an admin to upgrade %s", minVolumeAgent, cluster.Name))
}
```

The existing gates:

| Version | Constant | Feature |
| --- | --- | --- |
| 0.3.1 | `minSlotAgent` | Blue/green slots |
| 0.5.0 | `minScanAgent` | Scans the platform sends |
| 0.6.1 | `minSecretScanAgent` | Blocking secrets in the security gate |
| 0.7.0 | `minVolumeAgent` | Volumes |
| 0.8.1 | `minStartOrderAgent` | Starting all instances together |
| 0.10.0 | `minBuildOptionsAgent` | Build context and target |
| 0.14.0 | `minTelemetryAgent` | Observability |
| 0.17.0 | `minBuildpacksAgent` | Building without a Dockerfile |
| 0.18.0 | `minRebaseAgent` | Base image updates |
| 0.23.0 | `minScanResumeAgent` | Sending a scan again after the agent reconnects |
| 0.24.0 | `minImageEnvAgent` | Scanning again to read the variables an image sets |

Check where the work happens. Build options are checked against the build cluster's agent, which may not be the app's cluster.

## What agent tests must cover

The agent is the last line of defence if the backend or the network is compromised. Its tests prove what it refuses. Run them with `cd agent && go test ./...`; they need no cluster.

A change to the agent should keep, and extend where it applies, tests for:

- **Forged or tampered bundles.** A bad signature, a changed payload, a bundle for another cluster or scope, a swapped bundle (`agent/internal/bundle/verify_test.go`).
- **Replays.** A bundle no newer than the applied revision is refused (`TestOldBundleCannotBeReplayed`).
- **Secrets.** Sealed secrets open only for the bundle they were signed with, and only with this agent's key.
- **Builds and scans.** They must be signed for this cluster, and scans must name a digest-pinned image.
- **Kinds.** Anything outside the allow-list in `agent/internal/apply/apply.go` is refused (`TestRefusesKindsOutsideTheAllowList`), and so are plain Secret manifests.
- **Namespaces.** Namespaced objects must be in a Namespace from the same bundle. Existing namespaces aduana doesn't manage, and namespaces owned by another environment, are refused.
- **Pruning.** Only objects that left the bundle are pruned, and a failed apply prunes nothing.

If you add a kind to the allow-list, also add the verbs to the agent's ClusterRole in `installTemplate`, and gate it on the new agent version.
