-- name: NewID :one
SELECT uuidv7()::uuid;

-- name: CreateUser :one
INSERT INTO users (id, email, password_hash, display_name, quota_bytes)
VALUES (sqlc.arg(id), sqlc.arg(email), sqlc.narg(password_hash), sqlc.arg(display_name), sqlc.arg(quota_bytes))
RETURNING id;

-- name: SetRootNamespace :exec
UPDATE users SET root_namespace_id = sqlc.arg(namespace_id) WHERE id = sqlc.arg(id);

-- name: GetUserByEmail :one
SELECT id, password_hash FROM users WHERE lower(email) = lower(sqlc.arg(email));

-- name: GetUser :one
SELECT id, email, display_name, root_namespace_id FROM users WHERE id = $1;

-- name: EmailTaken :one
SELECT EXISTS (SELECT 1 FROM users WHERE lower(email) = lower(sqlc.arg(email)));

-- name: CreateNamespace :one
INSERT INTO namespaces (kind, owner_id) VALUES (sqlc.arg(kind), sqlc.arg(owner_id)) RETURNING id;

-- name: AddNamespaceMember :exec
INSERT INTO namespace_members (namespace_id, user_id, role)
VALUES (sqlc.arg(namespace_id), sqlc.arg(user_id), sqlc.arg(role));
