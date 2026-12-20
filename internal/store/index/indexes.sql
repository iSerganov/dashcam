-- The indexes that queries use. Rebuild adds them only once every row is in, which is faster.
CREATE INDEX IF NOT EXISTS events_by_ts            ON events(ts);
CREATE INDEX IF NOT EXISTS events_by_session_level ON events(session_id, level, ts);
CREATE INDEX IF NOT EXISTS events_by_agent         ON events(agent, level, ts);
CREATE INDEX IF NOT EXISTS events_by_model         ON events(provider, model, level, ts);
CREATE INDEX IF NOT EXISTS events_by_level         ON events(level, score, ts);
CREATE INDEX IF NOT EXISTS events_by_path          ON events(path);
CREATE INDEX IF NOT EXISTS events_by_host          ON events(remote_host) WHERE remote_host IS NOT NULL;
CREATE INDEX IF NOT EXISTS events_by_segment       ON events(segment);
