CREATE TABLE server_state (
  name TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
INSERT INTO server_state (name, value) VALUES ('latest_client_version', '');
