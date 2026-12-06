-- Migration 5: the slot, one version of a service that runs several versions
-- side by side (keep_versions). Rows written before it are plain services:
-- slot ''. agent_services gets the slot in its primary key, so it is made again.

ALTER TABLE steps ADD COLUMN slot TEXT NOT NULL DEFAULT '';
ALTER TABLE logs ADD COLUMN slot TEXT NOT NULL DEFAULT '';

CREATE TABLE agent_services_new (
    agent        TEXT NOT NULL REFERENCES agents(name) ON DELETE CASCADE,
    product      TEXT NOT NULL,
    environment  TEXT NOT NULL,
    service      TEXT NOT NULL,
    slot         TEXT NOT NULL DEFAULT '',
    module       TEXT NOT NULL,
    released     TEXT NOT NULL DEFAULT '{}',
    status       TEXT NOT NULL DEFAULT '{}',
    status_error TEXT NOT NULL DEFAULT '',
    updated      TEXT NOT NULL,
    PRIMARY KEY (agent, product, environment, service, slot)
);
INSERT INTO agent_services_new(agent, product, environment, service, slot, module, released, status, status_error, updated)
    SELECT agent, product, environment, service, '', module, released, status, status_error, updated FROM agent_services;
DROP TABLE agent_services;
ALTER TABLE agent_services_new RENAME TO agent_services;
