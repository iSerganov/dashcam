CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- The head of each chain, by name, "" for the main one: the hash of the last record indexed, and
-- the segment and offset of its line.
CREATE TABLE IF NOT EXISTS chains (
  name    TEXT PRIMARY KEY,
  head    TEXT NOT NULL,
  segment TEXT NOT NULL,
  offset  INTEGER NOT NULL
) WITHOUT ROWID;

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

-- at is the record's time in nanoseconds, which orders the records of every chain.
CREATE TABLE IF NOT EXISTS retentions (
  hash    TEXT PRIMARY KEY,
  segment INTEGER NOT NULL REFERENCES segments(id),
  at      INTEGER NOT NULL,
  by_size INTEGER NOT NULL,
  record  TEXT NOT NULL
);

-- One row per pause, keyed by the hash of the record that started it. segment holds that
-- record's line, and record the record; both are NULL once retention removed the line and kept the
-- pause. ended_segment holds the line of the resume that ended the pause. A pause ended by the
-- next one starting, which no resume names, has ended_at and no ended_segment. ended_at and
-- ended_by are NULL while the pause lasts. Times are in nanoseconds.
CREATE TABLE IF NOT EXISTS pauses (
  hash          TEXT PRIMARY KEY,
  segment       INTEGER REFERENCES segments(id),
  started_at    INTEGER NOT NULL,
  ended_at      INTEGER,
  ended_by      TEXT,
  ended_segment INTEGER REFERENCES segments(id),
  record        TEXT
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
