-- +goose Up
-- Vault key rotation (ADR 0012). A vault's key has numbered generations (epochs); every member holds one sealed
-- copy per epoch. Existing vaults are all at epoch 1.
ALTER TABLE namespaces ADD COLUMN key_epoch integer NOT NULL DEFAULT 1;
ALTER TABLE namespace_keys ADD COLUMN epoch integer NOT NULL DEFAULT 1;
ALTER TABLE namespace_keys DROP CONSTRAINT namespace_keys_pkey;
ALTER TABLE namespace_keys ADD PRIMARY KEY (namespace_id, user_id, epoch);
-- The epoch the client encrypted under; checked again at commit so a rotation cannot be raced.
ALTER TABLE upload_sessions ADD COLUMN key_epoch integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE upload_sessions DROP COLUMN key_epoch;
DELETE FROM namespace_keys WHERE epoch > 1;
ALTER TABLE namespace_keys DROP CONSTRAINT namespace_keys_pkey;
ALTER TABLE namespace_keys DROP COLUMN epoch;
ALTER TABLE namespace_keys ADD PRIMARY KEY (namespace_id, user_id);
ALTER TABLE namespaces DROP COLUMN key_epoch;
