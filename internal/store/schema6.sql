-- Proof is populated only by the registry reader. Existing releases stay unverified.
ALTER TABLE releases ADD COLUMN proof TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX release_manifest ON releases(product,json_extract(proof,'$.version')) WHERE proof <> '';

CREATE TABLE manifest_wait (
    product TEXT PRIMARY KEY,
    since TEXT NOT NULL,
    reason TEXT NOT NULL,
    notified TEXT NOT NULL
);

CREATE TABLE proven_tags (
    product TEXT NOT NULL,
    ref TEXT NOT NULL,
    version TEXT NOT NULL,
    digest TEXT NOT NULL,
    PRIMARY KEY (product,ref,version)
);
