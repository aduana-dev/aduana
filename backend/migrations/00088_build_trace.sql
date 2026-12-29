-- +goose Up

-- The trace a build belongs to, as a W3C traceparent value. A build waits in a queue
-- between the request that asked for it and the worker that sends it to a cluster, and
-- this carries the trace across, so the build's steps in the cluster and the deploy that
-- follows show up in the trace of whoever started them. Empty when nothing was traced,
-- which is always the case unless aduana pushes its own telemetry.
ALTER TABLE builds ADD COLUMN trace_context text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE builds DROP COLUMN trace_context;
