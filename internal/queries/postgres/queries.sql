-- name: InsertMigration :exec
INSERT INTO gindog_migrations (version, name, duration_ms, checksum)
VALUES ($1, $2, $3, $4);

-- name: DeleteMigration :exec
DELETE FROM gindog_migrations WHERE version = $1;

-- name: GetMigration :one
SELECT version, name, applied_at, duration_ms, checksum
FROM gindog_migrations
WHERE version = $1;

-- name: ListMigrations :many
SELECT version, name, applied_at, duration_ms, checksum
FROM gindog_migrations
ORDER BY version ASC;

-- name: InsertSeed :exec
INSERT INTO gindog_seeds (version, name, duration_ms)
VALUES ($1, $2, $3);

-- name: DeleteSeed :exec
DELETE FROM gindog_seeds WHERE version = $1;

-- name: GetSeed :one
SELECT version, name, applied_at, duration_ms
FROM gindog_seeds
WHERE version = $1;

-- name: ListSeeds :many
SELECT version, name, applied_at, duration_ms
FROM gindog_seeds
ORDER BY version ASC;
