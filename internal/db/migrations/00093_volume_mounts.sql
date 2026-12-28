-- Shared volumes (ADR 0138): one volume, several services.

-- +goose Up
-- The services that use a volume beside the one it belongs to (volumes.service_id), each at a path of its own.
CREATE TABLE volume_mounts (
    volume_id  uuid        NOT NULL REFERENCES volumes (id) ON DELETE CASCADE,
    service_id uuid        NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    mount_path text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (volume_id, service_id)
);
CREATE INDEX volume_mounts_service ON volume_mounts (service_id);

-- +goose Down
DROP TABLE volume_mounts;
