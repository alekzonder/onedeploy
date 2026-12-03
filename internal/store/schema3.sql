-- Migration 3: the release automation tried last on an environment, so
-- that status can say what automation waits for.

ALTER TABLE environments ADD COLUMN auto_target_release INTEGER NOT NULL DEFAULT 0;
