-- +goose Up

-- Ideas and problems people send about aduana itself, from the web app or through their
-- MCP client. Everyone signed in reads them, so the ID is a short number people can quote.
CREATE TABLE feedback (
  id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  kind              text NOT NULL CHECK (kind IN ('idea', 'problem')),
  title             text NOT NULL,
  details           text NOT NULL DEFAULT '',
  status            text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'planned', 'done', 'declined')),
  -- Why it was declined; empty otherwise.
  reason            text NOT NULL DEFAULT '',
  -- The MCP client it came through, such as Claude Code; empty from the web app.
  via               text NOT NULL DEFAULT '',
  created_by        uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at        timestamptz NOT NULL DEFAULT now(),
  status_changed_at timestamptz NOT NULL DEFAULT now(),
  CHECK ((status = 'declined') = (reason <> ''))
);
CREATE INDEX feedback_status ON feedback (status);

-- One +1 per person, whether they or their MCP client gave it. The author's is given for
-- them when they send it.
CREATE TABLE feedback_votes (
  feedback_id bigint NOT NULL REFERENCES feedback (id) ON DELETE CASCADE,
  user_id     uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (feedback_id, user_id)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON feedback TO aduana_app;
GRANT SELECT, INSERT, DELETE ON feedback_votes TO aduana_app;

-- +goose Down
DROP TABLE feedback_votes;
DROP TABLE feedback;
