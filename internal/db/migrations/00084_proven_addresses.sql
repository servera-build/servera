-- Whether an account's address is known to be its owner's. An invitation's link is also given to whoever
-- makes it, so making an account with one says nothing about the address; the link in the email does, and
-- so do a code mailed there and an identity provider that vouches for it.

-- +goose Up
ALTER TABLE users ADD COLUMN email_proven boolean NOT NULL DEFAULT false;
ALTER TABLE workspace_invites ADD COLUMN mail_token_hash bytea UNIQUE; -- sha256 of the secret in the emailed link

UPDATE users u SET email_proven = true WHERE password_hash = ''
    OR EXISTS (SELECT 1 FROM user_identities i WHERE i.user_id = u.id AND lower(i.email) = lower(u.email))
    OR (NOT admin AND EXISTS (SELECT 1 FROM audit_log a WHERE a.action = 'auth.email.change' AND a.actor_id = u.id
        AND a.data->>'to' = u.email));

-- +goose Down
ALTER TABLE workspace_invites DROP COLUMN mail_token_hash;
ALTER TABLE users DROP COLUMN email_proven;
