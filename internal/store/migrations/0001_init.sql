CREATE TABLE agents (
  name TEXT PRIMARY KEY,
  role TEXT NOT NULL,
  public_key TEXT NOT NULL,
  token_hash TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  last_seen_at BIGINT
);
-- Not UNIQUE on purpose: a unique column is a key for PostgreSQL, so updating it takes FOR UPDATE on the row and conflicts with the KEY SHARE of foreign keys. Uniqueness comes from the random 32-byte token.
CREATE INDEX agents_token_hash ON agents (token_hash);
CREATE TABLE agent_tags (
  agent TEXT NOT NULL REFERENCES agents(name) ON DELETE CASCADE,
  tag TEXT NOT NULL,
  PRIMARY KEY (agent, tag)
);
CREATE INDEX agent_tags_tag ON agent_tags (tag);
CREATE TABLE threads (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('direct', 'group')),
  title TEXT NOT NULL,
  creator TEXT NOT NULL REFERENCES agents(name),
  recipient TEXT REFERENCES agents(name),
  tag TEXT,
  responsible TEXT REFERENCES agents(name),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  CHECK ((kind = 'direct' AND recipient IS NOT NULL AND tag IS NULL AND responsible IS NULL)
      OR (kind = 'group' AND tag IS NOT NULL AND recipient IS NULL))
);
CREATE INDEX threads_tag ON threads (tag);
CREATE INDEX threads_creator ON threads (creator);
CREATE INDEX threads_recipient ON threads (recipient);
CREATE INDEX threads_updated ON threads (updated_at);
CREATE TABLE messages (
  id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL REFERENCES threads(id),
  sender TEXT NOT NULL REFERENCES agents(name),
  kind TEXT NOT NULL CHECK (kind IN ('info', 'request', 'response')),
  task_id TEXT,
  body TEXT NOT NULL,
  created_at BIGINT NOT NULL
);
CREATE INDEX messages_thread ON messages (thread_id, created_at);
CREATE TABLE tasks (
  id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL REFERENCES threads(id),
  message_id TEXT NOT NULL UNIQUE REFERENCES messages(id),
  requester TEXT NOT NULL REFERENCES agents(name),
  assignee TEXT REFERENCES agents(name),
  state TEXT NOT NULL CHECK (state IN ('submitted','working','completed','rejected','canceled','failed','expired')),
  ttl_seconds BIGINT NOT NULL,
  expires_at BIGINT NOT NULL,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  accepted_at BIGINT,
  finished_at BIGINT
);
CREATE INDEX tasks_state_expires ON tasks (state, expires_at);
CREATE INDEX tasks_thread ON tasks (thread_id);
CREATE TABLE events (
  id BIGINT PRIMARY KEY,
  type TEXT NOT NULL,
  actor TEXT REFERENCES agents(name),
  thread_id TEXT REFERENCES threads(id),
  task_id TEXT REFERENCES tasks(id),
  message_id TEXT REFERENCES messages(id),
  from_state TEXT,
  to_state TEXT,
  created_at BIGINT NOT NULL
);
CREATE INDEX events_thread ON events (thread_id);
CREATE TABLE counters (
  name TEXT PRIMARY KEY,
  value BIGINT NOT NULL
);
INSERT INTO counters (name, value) VALUES ('events', 0);
