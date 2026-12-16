-- +goose Up
-- Set whenever a member leaves or is removed from a vault (or their account is deleted); uploads are refused until
-- a member's client rotates the key (ADR 0012).
ALTER TABLE namespaces ADD COLUMN rotation_required boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE namespaces DROP COLUMN rotation_required;
