-- Migration 1: every table of stage 2. Times are RFC 3339 UTC text, JSON
-- columns are TEXT.

CREATE TABLE tokens (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	kind    TEXT NOT NULL,
	name    TEXT NOT NULL,
	hash    TEXT NOT NULL UNIQUE,
	pairs   TEXT NOT NULL DEFAULT '[]',
	created TEXT NOT NULL,
	revoked TEXT
);
CREATE UNIQUE INDEX tokens_live_name ON tokens(kind, name) WHERE revoked IS NULL;

CREATE TABLE releases (
	product  TEXT NOT NULL,
	number   INTEGER NOT NULL,
	revision TEXT NOT NULL,
	digest   TEXT NOT NULL,
	subject  TEXT NOT NULL DEFAULT '',
	created  TEXT NOT NULL,
	received TEXT NOT NULL,
	status   TEXT NOT NULL,
	reason   TEXT NOT NULL DEFAULT '',
	doc      TEXT NOT NULL,
	PRIMARY KEY (product, number)
);

CREATE TABLE environments (
	product          TEXT NOT NULL,
	environment      TEXT NOT NULL,
	desired_revision INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (product, environment)
);

CREATE TABLE revisions (
	product       TEXT NOT NULL,
	environment   TEXT NOT NULL,
	number        INTEGER NOT NULL,
	source        TEXT NOT NULL,
	content_hash  TEXT NOT NULL,
	doc           TEXT NOT NULL,
	created       TEXT NOT NULL,
	by_name       TEXT NOT NULL,
	deployment_id INTEGER,
	PRIMARY KEY (product, environment, number)
);

CREATE TABLE plans (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	product       TEXT NOT NULL,
	environment   TEXT NOT NULL,
	source        TEXT NOT NULL,
	status        TEXT NOT NULL,
	base_revision INTEGER NOT NULL DEFAULT 0,
	target        TEXT NOT NULL DEFAULT '',
	actions       TEXT NOT NULL DEFAULT '[]',
	checks        TEXT NOT NULL DEFAULT '[]',
	warnings      TEXT NOT NULL DEFAULT '[]',
	created       TEXT NOT NULL,
	by_name       TEXT NOT NULL,
	deployment_id INTEGER,
	error         TEXT NOT NULL DEFAULT ''
);
CREATE INDEX plans_pair ON plans(product, environment, id);

CREATE TABLE deployments (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	plan_id     INTEGER NOT NULL,
	product     TEXT NOT NULL,
	environment TEXT NOT NULL,
	status      TEXT NOT NULL,
	stage       TEXT NOT NULL DEFAULT '',
	revision    INTEGER NOT NULL DEFAULT 0,
	started     TEXT NOT NULL,
	finished    TEXT,
	by_name     TEXT NOT NULL,
	error       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX deployments_pair ON deployments(product, environment, id);
CREATE UNIQUE INDEX deployments_running ON deployments(product, environment) WHERE status = 'running';

CREATE TABLE steps (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	deployment_id INTEGER NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
	seq           INTEGER NOT NULL,
	stage         TEXT NOT NULL DEFAULT '',
	agent         TEXT NOT NULL,
	service       TEXT NOT NULL,
	kind          TEXT NOT NULL,
	status        TEXT NOT NULL,
	task_id       INTEGER,
	started       TEXT,
	finished      TEXT,
	error         TEXT NOT NULL DEFAULT '',
	serves        TEXT
);
CREATE UNIQUE INDEX steps_deployment ON steps(deployment_id, seq);

CREATE TABLE tasks (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	agent         TEXT NOT NULL,
	kind          TEXT NOT NULL,
	request       TEXT NOT NULL,
	status        TEXT NOT NULL,
	result        TEXT,
	deployment_id INTEGER,
	created       TEXT NOT NULL,
	sent          TEXT,
	finished      TEXT,
	log_next      INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX tasks_agent_status ON tasks(agent, status, id);
CREATE INDEX tasks_deployment ON tasks(deployment_id, id);

CREATE TABLE logs (
	deployment_id INTEGER NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
	seq           INTEGER NOT NULL,
	time          TEXT NOT NULL,
	agent         TEXT NOT NULL DEFAULT '',
	service       TEXT NOT NULL DEFAULT '',
	text          TEXT NOT NULL,
	PRIMARY KEY (deployment_id, seq)
);

CREATE TABLE agents (
	name       TEXT PRIMARY KEY,
	version    TEXT NOT NULL,
	serves     TEXT NOT NULL DEFAULT '[]',
	labels     TEXT NOT NULL DEFAULT '{}',
	modules    TEXT NOT NULL DEFAULT '[]',
	registered TEXT NOT NULL,
	last_seen  TEXT NOT NULL,
	disabled   INTEGER NOT NULL DEFAULT 0,
	instance   TEXT NOT NULL DEFAULT '',
	session    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE agent_services (
	agent        TEXT NOT NULL REFERENCES agents(name) ON DELETE CASCADE,
	product      TEXT NOT NULL,
	environment  TEXT NOT NULL,
	service      TEXT NOT NULL,
	module       TEXT NOT NULL,
	released     TEXT NOT NULL DEFAULT '{}',
	status       TEXT NOT NULL DEFAULT '{}',
	status_error TEXT NOT NULL DEFAULT '',
	updated      TEXT NOT NULL,
	PRIMARY KEY (agent, product, environment, service)
);

CREATE TABLE audit (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	time        TEXT NOT NULL,
	token_name  TEXT NOT NULL,
	token_kind  TEXT NOT NULL DEFAULT '',
	action      TEXT NOT NULL,
	product     TEXT NOT NULL DEFAULT '',
	environment TEXT NOT NULL DEFAULT '',
	detail      TEXT NOT NULL DEFAULT '',
	ok          INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX audit_pair ON audit(product, environment, id);
CREATE INDEX audit_token ON audit(token_kind, token_name, id);
