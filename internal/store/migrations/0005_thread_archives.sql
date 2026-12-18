-- One row per agent and thread, written only when the agent archives or
-- unarchives by hand. archived_at: archived by hand; kept_at: unarchived by
-- hand, which restarts the wait of the automatic archiving (see setArchived).
CREATE TABLE thread_archives (
  agent TEXT NOT NULL REFERENCES agents(name),
  thread_id TEXT NOT NULL REFERENCES threads(id),
  archived_at BIGINT,
  kept_at BIGINT,
  PRIMARY KEY (agent, thread_id)
);
