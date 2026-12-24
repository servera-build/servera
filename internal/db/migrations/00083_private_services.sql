-- Whether an app may get its domain by itself, when it first answers HTTP in an environment. A service that
-- came with a Compose file, a template or a project moved here has the addresses that asked for; the
-- others stay inside the project. The services people made one by one are the ones in the activity log.
--
-- unasked: a domain that was opened by itself for one that nothing asked to open. It is listed as
-- something to look at until a person keeps it, puts it behind sign-in or removes it.

-- +goose Up
ALTER TABLE service_instances ADD COLUMN auto_domain boolean NOT NULL DEFAULT true;
ALTER TABLE domains ADD COLUMN unasked boolean NOT NULL DEFAULT false;

UPDATE service_instances SET auto_domain = false WHERE service_id NOT IN
    (SELECT target_id FROM audit_log WHERE action = 'service.create' AND target_id IS NOT NULL);
UPDATE domains SET unasked = true WHERE kind = 'generated' AND NOT protected
    AND id IN (SELECT target_id FROM audit_log WHERE action = 'domain.create' AND data->>'automatic' = 'true')
    AND service_id NOT IN (SELECT target_id FROM audit_log WHERE action = 'service.create' AND target_id IS NOT NULL);

-- +goose Down
ALTER TABLE domains DROP COLUMN unasked;
ALTER TABLE service_instances DROP COLUMN auto_domain;
