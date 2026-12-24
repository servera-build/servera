-- Where a move's source answers: Dokploy runs at an address of its own (ADR 0121). Empty for Railway.

-- +goose Up
ALTER TABLE migrations ADD COLUMN source_url text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE migrations DROP COLUMN source_url;
