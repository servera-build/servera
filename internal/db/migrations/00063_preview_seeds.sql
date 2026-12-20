-- +goose Up
-- Seeding a preview's databases from chosen backups (ADR 0085): one row per preview being
-- started, kept so a restart of Servera resumes it. doc holds each database's state and the apps
-- to deploy once the databases are seeded.
CREATE TABLE preview_seeds (
    environment_id  uuid PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
    project_id      uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    doc             jsonb NOT NULL,
    finished_at     timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX preview_seeds_unfinished ON preview_seeds (created_at) WHERE finished_at IS NULL;

-- +goose Down
DROP TABLE preview_seeds;
