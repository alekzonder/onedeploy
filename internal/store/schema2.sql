-- Migration 2: stage 3. Every new column has a default, so the rows of
-- migration 1 stay valid.

ALTER TABLE environments ADD COLUMN hold INTEGER NOT NULL DEFAULT 0;
ALTER TABLE environments ADD COLUMN hold_by TEXT NOT NULL DEFAULT '';
ALTER TABLE environments ADD COLUMN hold_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE environments ADD COLUMN verified_release INTEGER NOT NULL DEFAULT 0;
ALTER TABLE environments ADD COLUMN auto_target_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE environments ADD COLUMN auto_outcome TEXT NOT NULL DEFAULT '';
ALTER TABLE environments ADD COLUMN auto_agents TEXT NOT NULL DEFAULT '';
ALTER TABLE environments ADD COLUMN auto_notified INTEGER NOT NULL DEFAULT 0;

ALTER TABLE plans ADD COLUMN auto INTEGER NOT NULL DEFAULT 0;

CREATE TABLE pins (
	product     TEXT NOT NULL,
	environment TEXT NOT NULL,
	service     TEXT NOT NULL,
	version     TEXT NOT NULL,
	by_name     TEXT NOT NULL,
	created     TEXT NOT NULL,
	PRIMARY KEY (product, environment, service)
);
