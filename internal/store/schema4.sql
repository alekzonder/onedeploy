-- Migration 4: who made a release, and what the builder reported.
-- made_by is how the release came to be (report, registry, create, push);
-- by_name is the token of create and push, empty for the master's own.
-- build_outcomes is the last known outcome of every build of a product;
-- build_reports is the last run report of the builder, one row per product.

ALTER TABLE releases ADD COLUMN made_by TEXT NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN by_name TEXT NOT NULL DEFAULT '';

CREATE TABLE build_outcomes (
    product  TEXT    NOT NULL,
    build    TEXT    NOT NULL,
    status   TEXT    NOT NULL,
    done     INTEGER NOT NULL,
    revision TEXT    NOT NULL DEFAULT '',
    reported TEXT    NOT NULL,
    PRIMARY KEY (product, build)
);

CREATE TABLE build_reports (
    product      TEXT PRIMARY KEY,
    digest       TEXT    NOT NULL,
    received     TEXT    NOT NULL,
    revision     TEXT    NOT NULL DEFAULT '',
    subject      TEXT    NOT NULL DEFAULT '',
    clean        INTEGER NOT NULL,
    complete     INTEGER NOT NULL,
    builds_error TEXT    NOT NULL DEFAULT '',
    used         INTEGER NOT NULL DEFAULT 0
);
