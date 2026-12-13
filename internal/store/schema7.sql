ALTER TABLE plans ADD COLUMN replaces INTEGER NOT NULL DEFAULT 0;
ALTER TABLE plans ADD COLUMN retry_of INTEGER NOT NULL DEFAULT 0;
ALTER TABLE deployments ADD COLUMN recovery TEXT NOT NULL DEFAULT '';
ALTER TABLE deployments ADD COLUMN replaces INTEGER NOT NULL DEFAULT 0;
ALTER TABLE deployments ADD COLUMN replaced_by INTEGER NOT NULL DEFAULT 0;
ALTER TABLE deployments ADD COLUMN retry_of INTEGER NOT NULL DEFAULT 0;
CREATE TABLE deployment_attempts (
    deployment_id INTEGER NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    number INTEGER NOT NULL,
    attempt TEXT NOT NULL,
    PRIMARY KEY (deployment_id,number)
);
-- A timeout on the master cannot establish that the agent stopped working.
ALTER TABLE tasks ADD COLUMN unconfirmed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN late_result TEXT;
CREATE INDEX tasks_unconfirmed ON tasks(agent) WHERE unconfirmed=1;
