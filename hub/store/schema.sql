-- agent-fleet hub schema v1 (SQLite; Postgres port keeps the same shape).
-- JSON columns hold proto structs encoded as JSON text.
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL);

CREATE TABLE IF NOT EXISTS nodes (
  id              TEXT PRIMARY KEY,
  name            TEXT NOT NULL,
  hostname        TEXT NOT NULL,
  os              TEXT NOT NULL,
  arch            TEXT NOT NULL,
  public_key      TEXT NOT NULL UNIQUE,
  daemon_version  TEXT NOT NULL DEFAULT '',
  proto_version   INTEGER NOT NULL DEFAULT 0,
  labels          TEXT NOT NULL DEFAULT '{}',
  admin_state     TEXT NOT NULL DEFAULT 'active',   -- NodeAdminMachine
  presence        TEXT NOT NULL DEFAULT 'offline',
  last_seen_at    TEXT,
  inventory       TEXT NOT NULL DEFAULT '{}',        -- InventoryBody
  capabilities    TEXT NOT NULL DEFAULT '[]',
  next_cseq       INTEGER NOT NULL DEFAULT 1,        -- next command seq to assign
  acked_cseq      INTEGER NOT NULL DEFAULT 0,        -- highest cseq node durably stored
  last_eseq       INTEGER NOT NULL DEFAULT 0,        -- highest event seq stored from node
  enrolled_at     TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS machine_groups (
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, description TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS machine_group_members (
  group_id TEXT NOT NULL REFERENCES machine_groups(id) ON DELETE CASCADE,
  node_id  TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  PRIMARY KEY (group_id, node_id)
);

CREATE TABLE IF NOT EXISTS goal_groups (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
  default_autonomy TEXT NOT NULL DEFAULT '', archived INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS projects (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, vcs_remote TEXT UNIQUE,
  default_branch TEXT NOT NULL DEFAULT '', default_autonomy TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS project_locations (
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  node_id    TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  path       TEXT NOT NULL,
  discovered INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (project_id, node_id, path)
);

CREATE TABLE IF NOT EXISTS dispatches (
  id TEXT PRIMARY KEY, instruction TEXT NOT NULL, target TEXT NOT NULL,
  autonomy TEXT NOT NULL DEFAULT '', workdir_mode TEXT NOT NULL DEFAULT 'in_place',
  goal_group_id TEXT REFERENCES goal_groups(id), created_by TEXT NOT NULL, created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
  id                TEXT PRIMARY KEY,
  node_id           TEXT NOT NULL REFERENCES nodes(id),
  project_id        TEXT NOT NULL REFERENCES projects(id),
  agent_kind        TEXT NOT NULL,
  goal_group_id     TEXT REFERENCES goal_groups(id),
  dispatch_id       TEXT REFERENCES dispatches(id),
  origin            TEXT NOT NULL DEFAULT 'managed',
  title             TEXT NOT NULL DEFAULT '',
  state             TEXT NOT NULL,                    -- SessionMachine
  state_version     INTEGER NOT NULL DEFAULT 0,
  autonomy          TEXT NOT NULL,
  native_session_id TEXT,
  workdir           TEXT NOT NULL DEFAULT '',
  worktree          TEXT,
  last_turn_outcome TEXT NOT NULL DEFAULT '',
  summary           TEXT NOT NULL DEFAULT '',
  unread            INTEGER NOT NULL DEFAULT 0,
  usage             TEXT,
  created_at        TEXT NOT NULL,
  updated_at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_by_node    ON sessions(node_id, state);
CREATE INDEX IF NOT EXISTS sessions_by_project ON sessions(project_id);
CREATE INDEX IF NOT EXISTS sessions_by_goal    ON sessions(goal_group_id);
CREATE UNIQUE INDEX IF NOT EXISTS sessions_native
  ON sessions(node_id, agent_kind, native_session_id) WHERE native_session_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS turns (
  id TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  idx INTEGER NOT NULL, command_id TEXT, input TEXT NOT NULL,
  started_at TEXT, ended_at TEXT, outcome TEXT NOT NULL DEFAULT '', summary TEXT NOT NULL DEFAULT '',
  UNIQUE (session_id, idx)
);

-- Hub -> node reliable stream. (node_id, seq) is the cseq.
CREATE TABLE IF NOT EXISTS commands (
  id           TEXT PRIMARY KEY,
  node_id      TEXT NOT NULL REFERENCES nodes(id),
  seq          INTEGER NOT NULL,
  session_id   TEXT REFERENCES sessions(id),
  kind         TEXT NOT NULL,
  body         TEXT NOT NULL DEFAULT '{}',
  state        TEXT NOT NULL,                         -- CommandMachine
  deadline     TEXT,
  error        TEXT,
  created_at   TEXT NOT NULL,
  delivered_at TEXT,
  finished_at  TEXT,
  UNIQUE (node_id, seq)
);
CREATE INDEX IF NOT EXISTS commands_outstanding ON commands(node_id, seq) WHERE state = 'queued';

-- Node -> hub reliable stream, archived. (node_id, seq) is the eseq.
CREATE TABLE IF NOT EXISTS events (
  id          TEXT PRIMARY KEY,                       -- event_id (dedupe)
  node_id     TEXT NOT NULL REFERENCES nodes(id),
  seq         INTEGER NOT NULL,
  kind        TEXT NOT NULL,
  session_id  TEXT,
  command_id  TEXT,
  at          TEXT NOT NULL,
  body        TEXT NOT NULL DEFAULT '{}',
  UNIQUE (node_id, seq)
);
CREATE INDEX IF NOT EXISTS events_by_session ON events(session_id, at);

CREATE TABLE IF NOT EXISTS approvals (
  id TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id), turn_id TEXT,
  tool TEXT NOT NULL, summary TEXT NOT NULL, detail TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,                                -- ApprovalMachine
  decided_by TEXT, decided_at TEXT, created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS approvals_pending ON approvals(session_id) WHERE state = 'pending';

-- Global change feed for GUI sync. hub_seq is the cursor.
CREATE TABLE IF NOT EXISTS changes (
  hub_seq   INTEGER PRIMARY KEY AUTOINCREMENT,
  entity    TEXT NOT NULL,
  entity_id TEXT NOT NULL,
  op        TEXT NOT NULL,
  data      TEXT,
  ts        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS changes_by_entity ON changes(entity, entity_id);

CREATE TABLE IF NOT EXISTS enroll_tokens (
  id TEXT PRIMARY KEY, token_sha256 TEXT NOT NULL UNIQUE,
  machine_group_ids TEXT NOT NULL DEFAULT '[]', labels TEXT NOT NULL DEFAULT '{}',
  state TEXT NOT NULL,                                -- EnrollTokenMachine
  expires_at TEXT NOT NULL, used_by_node TEXT, created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS api_tokens (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, token_sha256 TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL, last_used_at TEXT, revoked INTEGER NOT NULL DEFAULT 0,
  expires_at TEXT                                     -- V0.5: login tokens expire; admin tokens do not
);

-- Operator accounts for the web console (V0.5). password_hash is PBKDF2-SHA256.
CREATE TABLE IF NOT EXISTS operators (
  username TEXT PRIMARY KEY, password_hash TEXT NOT NULL,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);

-- Conversation content of observed sessions (V0.5), keyed by the line's byte
-- offset in the native transcript so re-sent lines are ignored.
CREATE TABLE IF NOT EXISTS observed_messages (
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  pos        INTEGER NOT NULL,                       -- byte offset of the line
  role       TEXT NOT NULL,
  tool       TEXT NOT NULL DEFAULT '',
  text       TEXT NOT NULL,
  at         TEXT,
  PRIMARY KEY (session_id, pos)
);

CREATE TABLE IF NOT EXISTS idempotency_keys (
  key TEXT PRIMARY KEY, response TEXT NOT NULL, status INTEGER NOT NULL, created_at TEXT NOT NULL
);

-- Append-only audit: operator actions, approval decisions, FSM anomalies.
CREATE TABLE IF NOT EXISTS audit_log (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts TEXT NOT NULL, actor TEXT NOT NULL,
  action TEXT NOT NULL, entity TEXT, entity_id TEXT, detail TEXT
);

-- Hub-wide switches (V0.2): key -> JSON value, e.g. emergency_stop.
CREATE TABLE IF NOT EXISTS hub_settings (
  key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_by_at ON events(at);
CREATE INDEX IF NOT EXISTS sessions_by_dispatch ON sessions(dispatch_id);
CREATE INDEX IF NOT EXISTS sessions_by_updated  ON sessions(updated_at);
-- Indexes on columns added by migration live in store.go (postMigrate).

-- V0.8 agent profiles (design §5.2). body is a proto.ProfileBody.
CREATE TABLE IF NOT EXISTS agent_profiles (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, agent_kind TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 1, body TEXT NOT NULL DEFAULT '{}',
  archived INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS profile_assignments (
  profile_id TEXT NOT NULL REFERENCES agent_profiles(id) ON DELETE CASCADE,
  scope TEXT NOT NULL, scope_id TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (profile_id, scope, scope_id)
);
CREATE INDEX IF NOT EXISTS profile_assignments_by_scope ON profile_assignments(scope, scope_id);

-- V0.8 remote terminal and login wizard sessions (design §5.4). recording is an
-- asciicast v2 recording of a shell's output; login wizards are not
-- recorded (their output carries login links). Kept 30 days.
CREATE TABLE IF NOT EXISTS terminal_sessions (
  id TEXT PRIMARY KEY, node_id TEXT NOT NULL, operator TEXT NOT NULL, kind TEXT NOT NULL,
  agent_kind TEXT NOT NULL DEFAULT '', started_at TEXT NOT NULL, ended_at TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '', exit_code INTEGER, recording TEXT
);
CREATE INDEX IF NOT EXISTS terminal_sessions_by_node ON terminal_sessions(node_id, started_at);

-- V0.8 secrets (design §5.3): AES-256-GCM with a key kept outside the
-- database (secrets.key next to it); the value is never stored in clear.
CREATE TABLE IF NOT EXISTS secrets (
  name TEXT PRIMARY KEY, nonce BLOB NOT NULL, ciphertext BLOB NOT NULL,
  updated_at TEXT NOT NULL, updated_by TEXT NOT NULL DEFAULT ''
);
