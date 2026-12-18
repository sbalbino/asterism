ALTER TABLE agents ADD COLUMN person_name TEXT NOT NULL DEFAULT '';
ALTER TABLE agents ADD COLUMN agent_name TEXT NOT NULL DEFAULT '';
CREATE TABLE messages_new (
  id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL REFERENCES threads(id),
  sender TEXT NOT NULL REFERENCES agents(name),
  kind TEXT NOT NULL CHECK (kind IN ('info', 'request', 'response', 'context-request', 'context')),
  task_id TEXT,
  body TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  via TEXT CHECK (via IN ('reviewed', 'auto', 'person'))
);
INSERT INTO messages_new (id, thread_id, sender, kind, task_id, body, created_at) SELECT id, thread_id, sender, kind, task_id, body, created_at FROM messages;
DROP TABLE messages;
ALTER TABLE messages_new RENAME TO messages;
CREATE INDEX messages_thread ON messages (thread_id, created_at);
CREATE TABLE tasks_new (
  id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL REFERENCES threads(id),
  message_id TEXT NOT NULL UNIQUE REFERENCES messages(id),
  requester TEXT NOT NULL REFERENCES agents(name),
  assignee TEXT REFERENCES agents(name),
  state TEXT NOT NULL CHECK (state IN ('submitted','working','input-required','completed','rejected','canceled','failed','expired')),
  ttl_seconds BIGINT NOT NULL,
  expires_at BIGINT NOT NULL,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  accepted_at BIGINT,
  finished_at BIGINT,
  requester_mode TEXT NOT NULL DEFAULT 'manual' CHECK (requester_mode IN ('manual', 'auto')),
  assignee_mode TEXT CHECK (assignee_mode IN ('manual', 'auto')),
  verdict TEXT CHECK (verdict IN ('seguro', 'suspeito', 'fora_da_atuacao')),
  accept_alerts_high BIGINT,
  accept_alerts_medium BIGINT
);
INSERT INTO tasks_new (id, thread_id, message_id, requester, assignee, state, ttl_seconds, expires_at, created_at, updated_at, accepted_at, finished_at) SELECT id, thread_id, message_id, requester, assignee, state, ttl_seconds, expires_at, created_at, updated_at, accepted_at, finished_at FROM tasks;
DROP TABLE tasks;
ALTER TABLE tasks_new RENAME TO tasks;
CREATE INDEX tasks_state_expires ON tasks (state, expires_at);
CREATE INDEX tasks_thread ON tasks (thread_id);
