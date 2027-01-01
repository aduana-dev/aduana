---
title: Monitor aduana itself
description: What aduana's own components log, and how to have the backend and the agents push their traces, metrics and logs to your OpenTelemetry collector.
sidebar:
  order: 8
---

This page is about watching aduana, not the apps it runs. For apps, see [Logs and metrics](/docs/user-guide/logs-and-metrics/).

Every aduana component logs JSON lines to standard output. The backend and the agents can also push traces, metrics and logs over OTLP, the OpenTelemetry protocol, to a collector you name. Nothing is pushed until you name one. aduana has no endpoint to scrape: it only pushes.

## Logs

| Component | What it writes |
| --- | --- |
| Backend | JSON, one object per line |
| Agent | JSON, one object per line, including what the Kubernetes client library logs |
| Web (nginx) | The access log is JSON, and leaves query strings out. The error log is nginx's own text format: only nginx's commercial build writes it as JSON. Its lines quote the failing request whole, query string included. |
| Telemetry pod (the collector and the eBPF container on each node of an observed cluster) | JSON |
| Trivy server | Trivy's own text format. Trivy has no JSON option for its log. |

A program that can't start, or that crashes, may end with a line of plain text: a Go panic, or the collector's complaint about its configuration. Build and scan Jobs in clusters write what their tools write. That output is the app's build log, which developers read in aduana.

### Fields

Every line from the backend and the agent has these:

| Field | What it is |
| --- | --- |
| `time` | When, in RFC 3339 with nanoseconds |
| `level` | `DEBUG`, `INFO`, `WARN` or `ERROR` |
| `msg` | What happened |
| `service` | `aduana-backend` or `aduana-agent` |
| `version` | The release for the backend, the agent's own version for the agent |
| `request_id` | The request the line belongs to, when it has one. The same value is in the response's `X-Request-Id` header and in the audit log. |
| `trace_id`, `span_id` | The trace the line belongs to, when telemetry is on |

The rest depends on the line. A failure has `error`. The backend also logs one line per API request, once it has ended:

```json
{"time":"2026-12-29T15:17:51.62Z","level":"INFO","msg":"request","service":"aduana-backend","version":"0.22.0","method":"POST","route":"/api/v1/projects/{projectID}/environments/{environmentID}/apps/{appID}/deploy","path":"/api/v1/projects/e136…/environments/cffe…/apps/17a8…/deploy","status":202,"duration_s":0.042,"bytes":57,"client":"10.0.3.7","user":"dda563a5-…","request_id":"797677bc-…","trace_id":"d07edfed…","span_id":"6c9cac14…"}
```

Successful reads are logged at `debug`, because every open canvas polls. Changes and refused requests are at `info`, and failures of aduana's own (5xx) at `error`. Health checks aren't logged. A stream or an agent's connection is logged when it closes.

The web pods' access lines use the same names: `time`, `level`, `msg`, `service` (`aduana-web`), `method`, `path`, `status`, `duration_s`, `bytes`, `client`, `forwarded_for`, `user_agent` and `request_id`. For a request the backend answered, `request_id` is the backend's, so one request can be followed through both.

### Settings

Both the backend and the agent read these:

| Variable | Default | Description |
| --- | --- | --- |
| `ADUANA_LOG_LEVEL` | `info` | The lowest level logged: `debug`, `info`, `warn` or `error`. |
| `ADUANA_LOG_FORMAT` | `json` | `text` writes `key=value` lines instead, for reading in a terminal. |

With the Helm chart, set the backend's level with `config.logLevel`. The install manifest doesn't set either for the agent.

## Push traces, metrics and logs

The backend and the agent read the standard OpenTelemetry variables. A signal is pushed when an endpoint is set for it, or for all signals.

| Variable | Description |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Your collector, such as `http://otel-collector.observability:4318`. Setting it turns all three signals on. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf`, the default, or `grpc`. Nothing else is supported. |
| `OTEL_EXPORTER_OTLP_HEADERS` | Headers to send, as `name=value` pairs separated by commas, such as a token. |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, `…_METRICS_ENDPOINT`, `…_LOGS_ENDPOINT` | An endpoint for one signal. Each has a matching `…_PROTOCOL`. |
| `OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER`, `OTEL_LOGS_EXPORTER` | `none` turns one signal off. The only other value is `otlp`. |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | Which requests are traced. See [How much is traced](#how-much-is-traced). |
| `OTEL_RESOURCE_ATTRIBUTES` | More to say about this install in everything it pushes, such as `deployment.environment.name=production`. |
| `OTEL_METRIC_EXPORT_INTERVAL` | How often metrics are pushed, in milliseconds. The default is a minute. |
| `OTEL_SDK_DISABLED` | `true` turns everything off, whatever else is set. |

Logs are pushed as well as written to standard output. If you already collect the pods' output, set `OTEL_LOGS_EXPORTER=none` so each line doesn't arrive twice.

The service name is `aduana-backend` or `aduana-agent`, and `service.instance.id` is the pod's name.

### The backend

With the Helm chart:

```yaml
config:
  otlp:
    endpoint: http://otel-collector.observability:4318
    protocol: http/protobuf
    resourceAttributes: deployment.environment.name=production
```

Other variables from the table go in `extraEnv`. Headers that hold a token go in the Secret named in `secrets.existingSecret`, as the key `OTEL_EXPORTER_OTLP_HEADERS`.

If you set `networkPolicy.backend.egress`, add a rule that lets the backend reach the collector.

### The agents

One setting tells every cluster's agent where to push, so every cluster has to reach that address:

| Variable (on the backend) | Default | Description |
| --- | --- | --- |
| `ADUANA_AGENT_OTLP_ENDPOINT` | None | An OTLP endpoint the clusters can reach. Empty, agents push nothing. |
| `ADUANA_AGENT_OTLP_PROTOCOL` | `http/protobuf` | Or `grpc`. |
| `ADUANA_AGENT_OTLP_HEADERS` | None | Headers the agents send, as `name=value` pairs separated by commas. |

With the Helm chart these are `agent.otlp.endpoint` and `agent.otlp.protocol`, and the key `ADUANA_AGENT_OTLP_HEADERS` in the Secret.

The backend writes them into each cluster's install manifest, as the agent's `OTEL_EXPORTER_OTLP_*` variables. Headers travel as the Secret `aduana-agent-otlp` in `aduana-system`. The manifest also names the cluster in what its agent pushes, as the resource attributes `aduana.cluster.id` and `k8s.cluster.name`.

A cluster follows a change the next time its manifest is applied: open the cluster on **Clusters**, choose **Update agent**, and run the command. It needs agent 0.22.0 or later. Older agents ignore the variables.

## What a trace covers

Each API request is a trace, named by its route, such as `POST /api/v1/projects/{projectID}/environments/{environmentID}/deploy`. Inside it are the Postgres queries it ran, each named as in `backend/queries`, and the calls it made to Git servers, registries, your identity provider and other replicas.

A deploy stays one trace across the backend and the cluster:

1. The request that deploys.
2. The agent fetching the bundle and applying it, as `apply bundle`.
3. The backend recording what the agent reported.

For an app built from a repo, the trace also has the build being sent to its cluster, the build there, and the deploy that follows it.

A trace ends where a deploy waits for a person or for a scan: a request for approval, or a deploy held until its image's scan is in. What happens next is a new trace. The lines in the log carry the IDs that tie them together.

These make no trace:

- Health checks, event streams and the agents' own connections.
- Background workers while they have nothing to do. A worker makes a trace when it sends a build or a scan, or delivers a webhook.
- Status reports, usage and log lines from agents. They are counted, not traced.

A trace someone sends along with an API request is linked to aduana's trace, not continued. Anyone can reach the API, and a caller who chose the trace could also choose that all their requests are sampled.

### How much is traced

By default every request is traced. With many people that is a lot of traces: each open canvas polls every few seconds. To keep one request in ten:

```
OTEL_TRACES_SAMPLER=parentbased_traceidratio
OTEL_TRACES_SAMPLER_ARG=0.1
```

Agents follow the backend's choice for each trace, so a deploy is kept whole or not at all.

## What is never recorded

Traces, metrics and the request log leave out anything that can hold a secret:

- Query strings. Sign-in codes travel there.
- Request and response headers and bodies.
- What a Postgres query was called with. Only its name is recorded.
- The address of an outbound call beyond its host. A webhook's path can be a secret by itself.
- The text of a telemetry query, and its values.

They do hold request paths, which contain the IDs of projects, environments and apps, the ID of the signed-in person, and client addresses. Treat the collector as you treat aduana's logs.

## Metrics

Names are OpenTelemetry's. A Prometheus-compatible store shows them with underscores and a unit, such as `http_server_request_duration_seconds`.

From the backend:

| Metric | What it measures | Split by |
| --- | --- | --- |
| `http.server.request.duration` | How long API requests take. Streams and health checks aren't counted. | `http.request.method`, `http.route`, `http.response.status_code` |
| `http.client.request.duration` | Calls the backend makes | `aduana.peer` (`git`, `registry`, `webhook`, `ecr`, `oidc`, `replica`), `server.address`, status |
| `db.client.operation.duration` | Postgres queries | `db.operation.name`, the query's name, and `error.type`, Postgres's error code |
| `db.client.connection.count`, `.max`, `.waits`, `.wait_time` | The connection pools | `db.client.connection.pool.name` (`app` or `owner`), state |
| `aduana.audit.events` | Every audit record written. This is how to count builds, deploys, sign-ins and refusals. | `aduana.action`, `aduana.outcome` |
| `aduana.agent.connections` | Agents connected to this replica | |
| `aduana.agent.messages`, `aduana.agent.message.duration` | Messages from agents, and how long each takes to handle | `aduana.agent.message` |
| `aduana.worker.duration`, `aduana.worker.errors` | Rounds of each background worker, and the rounds that logged an error | `aduana.worker` |
| `aduana.build.duration` | From sending a build to its cluster until the cluster said how it ended | `aduana.build.kind`, `aduana.outcome` |
| `aduana.builds.queued` | Builds waiting for a cluster. Every replica reports the same number. | |
| `aduana.scans`, `aduana.webhook.deliveries` | Scan results received, and webhook deliveries attempted | `aduana.outcome` |
| `aduana.event_streams` | Event and log streams browsers hold open | |

`http.request.method` is `_OTHER` for a method outside the standard ones. A request's span is then named `HTTP`, followed by the route.

`db.client.operation.duration` has one set of series per query, and there are several hundred queries. Drop it in your collector if your metric store charges by series.

From each agent:

| Metric | What it measures | Split by |
| --- | --- | --- |
| `aduana.agent.connected` | 1 while connected to aduana | |
| `aduana.agent.leader` | 1 on the replica that does the work | |
| `aduana.agent.sessions` | Connections made. More than the odd one means the connection keeps dropping. | |
| `aduana.agent.bundle.apply.duration` | Applying a bundle | `aduana.bundle.kind` (`environment` or `cluster`), `aduana.outcome` |
| `aduana.agent.builds.running`, `aduana.agent.build.duration` | Builds and base image updates | `aduana.build.kind`, `aduana.outcome` |
| `aduana.agent.scan.duration`, `aduana.agent.query.duration` | Scans, and queries against the cluster's telemetry store | `aduana.outcome` |
| `http.client.request.duration` | Calls to the Kubernetes API | `http.request.method`, status |

Both also report Go's runtime metrics: memory, goroutines and allocation.

## Dashboards

The repository has four Grafana dashboards in `deploy/observability/dashboards/`: an overview, the backend, the agents and the logs. Import them into your Grafana, or mount them with a provider like `deploy/observability/provisioning.yaml`. Each asks which data sources to read.

They expect a Prometheus-compatible store for metrics and Loki for logs, both fed over OTLP. The agents dashboard tells clusters apart by `k8s.cluster.name`, so your metric store has to keep that resource attribute as a label. In Prometheus that is `promote_resource_attributes`.

For development, `make watch` runs a Grafana with these dashboards. See [Development setup](/docs/contributing/development-setup/#see-aduanas-own-telemetry).

## A collector to start from

aduana needs nothing special from the collector: an OTLP receiver, and exporters for wherever you keep each signal.

```yaml
receivers:
  otlp:
    protocols:
      http: { endpoint: 0.0.0.0:4318 }
      grpc: { endpoint: 0.0.0.0:4317 }
processors:
  batch: {}
exporters:
  otlp/traces: { endpoint: tempo.observability:4317, tls: { insecure: true } }
  otlphttp/metrics: { endpoint: http://prometheus.observability:9090/api/v1/otlp }
  otlphttp/logs: { endpoint: http://loki.observability:3100/otlp }
service:
  pipelines:
    traces: { receivers: [otlp], processors: [batch], exporters: [otlp/traces] }
    metrics: { receivers: [otlp], processors: [batch], exporters: [otlphttp/metrics] }
    logs: { receivers: [otlp], processors: [batch], exporters: [otlphttp/logs] }
```
