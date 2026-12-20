CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- A segment's name carries its chain's folder. Inside a chain, ids grow in write order, as the
-- names sort.
CREATE TABLE IF NOT EXISTS segments (
  id    INTEGER PRIMARY KEY,
  chain TEXT NOT NULL,
  name  TEXT NOT NULL UNIQUE
);

CREATE TABLE IF NOT EXISTS sessions (
  id            TEXT PRIMARY KEY,
  agent         TEXT NOT NULL,
  agent_version TEXT,
  agent_vendor  TEXT,
  models        TEXT,
  workspace     TEXT,
  started_at    INTEGER,
  ended_at      INTEGER,
  worst_score   INTEGER,
  counts        TEXT,
  net           TEXT,
  segment       INTEGER NOT NULL REFERENCES segments(id)
);

CREATE TABLE IF NOT EXISTS retentions (
  hash    TEXT PRIMARY KEY,
  segment INTEGER NOT NULL REFERENCES segments(id),
  by_size INTEGER NOT NULL,
  record  TEXT NOT NULL
);

-- Values repeated on many event rows are stored once, here, and referenced by id.
CREATE TABLE IF NOT EXISTS strings (
  id    INTEGER PRIMARY KEY,
  value TEXT NOT NULL UNIQUE
);


CREATE TABLE IF NOT EXISTS events (
  id          TEXT PRIMARY KEY,
  ts          INTEGER NOT NULL,
  session_id  INTEGER REFERENCES strings(id),
  agent       INTEGER REFERENCES strings(id),
  provider    INTEGER REFERENCES strings(id),
  model       INTEGER REFERENCES strings(id),
  kind        INTEGER NOT NULL REFERENCES strings(id),
  level       INTEGER NOT NULL,
  score       INTEGER NOT NULL,
  path        TEXT,
  remote_host TEXT,
  tool_use_id TEXT,
  rules       TEXT,
  count       INTEGER,
  segment     INTEGER NOT NULL REFERENCES segments(id),
  offset      INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS events_by_ts            ON events(ts);
CREATE INDEX IF NOT EXISTS events_by_session_level ON events(session_id, level, ts);
CREATE INDEX IF NOT EXISTS events_by_agent         ON events(agent, level, ts);
CREATE INDEX IF NOT EXISTS events_by_model         ON events(provider, model, level, ts);
CREATE INDEX IF NOT EXISTS events_by_level         ON events(level, score, ts);
CREATE INDEX IF NOT EXISTS events_by_path          ON events(path);
CREATE INDEX IF NOT EXISTS events_by_host          ON events(remote_host) WHERE remote_host IS NOT NULL;
CREATE INDEX IF NOT EXISTS events_by_segment       ON events(segment);
