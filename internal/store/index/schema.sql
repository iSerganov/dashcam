CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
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
  segment       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS retentions (
  hash    TEXT PRIMARY KEY,
  segment TEXT NOT NULL,
  by_size INTEGER NOT NULL,
  record  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS events (
  id          TEXT PRIMARY KEY,
  ts          INTEGER NOT NULL,
  session_id  TEXT REFERENCES sessions(id),
  agent       TEXT,
  provider    TEXT,
  model       TEXT,
  kind        TEXT NOT NULL,
  level       INTEGER NOT NULL,
  score       INTEGER NOT NULL,
  path        TEXT,
  remote_host TEXT,
  tool_use_id TEXT,
  rules       TEXT,
  count       INTEGER,
  segment     TEXT NOT NULL,
  offset      INTEGER NOT NULL,
  hash        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS events_by_ts            ON events(ts);
CREATE INDEX IF NOT EXISTS events_by_session_level ON events(session_id, level, ts);
CREATE INDEX IF NOT EXISTS events_by_agent         ON events(agent, level, ts);
CREATE INDEX IF NOT EXISTS events_by_model         ON events(provider, model, level, ts);
CREATE INDEX IF NOT EXISTS events_by_level         ON events(level, score, ts);
CREATE INDEX IF NOT EXISTS events_by_path          ON events(path);
CREATE INDEX IF NOT EXISTS events_by_host          ON events(remote_host) WHERE remote_host IS NOT NULL;
