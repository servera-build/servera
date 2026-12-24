-- Projects saved as templates (ADR 0124). What a template holds is encrypted: the values of variables
-- are in it.

-- +goose Up
CREATE TABLE project_templates (
    id           uuid PRIMARY KEY,
    workspace_id uuid NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name         text NOT NULL,
    description  text NOT NULL DEFAULT '',
    content_enc  bytea NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX project_templates_name ON project_templates (workspace_id, lower(name));

-- +goose Down
DROP TABLE project_templates;
