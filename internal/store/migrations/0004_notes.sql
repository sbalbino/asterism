CREATE TABLE notes (
  id TEXT PRIMARY KEY,
  author TEXT NOT NULL REFERENCES agents(name),
  title TEXT NOT NULL,
  body TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  retired_at BIGINT
);
CREATE INDEX notes_updated ON notes (updated_at);
CREATE INDEX notes_author ON notes (author);
CREATE TABLE note_tags (
  note_id TEXT NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
  tag TEXT NOT NULL,
  PRIMARY KEY (note_id, tag)
);
CREATE INDEX note_tags_tag ON note_tags (tag);
ALTER TABLE events ADD COLUMN note_id TEXT REFERENCES notes(id);
