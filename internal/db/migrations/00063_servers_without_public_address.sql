-- +goose Up
-- A server behind a router (ADR 0085): it reaches the others, nothing on the internet reaches it.
-- It takes no work on its own, does not vote and serves no public traffic.
ALTER TABLE nodes ADD COLUMN public boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE nodes DROP COLUMN public;
