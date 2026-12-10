-- name: InsertMigration :exec
INSERT INTO peng_migrations (version, name, duration_ms, checksum)
VALUES (?1, ?2, ?3, ?4);

-- name: DeleteMigration :exec
DELETE FROM peng_migrations WHERE version = ?1;

-- name: GetMigration :one
SELECT version, name, applied_at, duration_ms, checksum
FROM peng_migrations
WHERE version = ?1;

-- name: ListMigrations :many
SELECT version, name, applied_at, duration_ms, checksum
FROM peng_migrations
ORDER BY version ASC;

-- name: InsertSeed :exec
INSERT INTO peng_seeds (version, name, duration_ms)
VALUES (?1, ?2, ?3);

-- name: DeleteSeed :exec
DELETE FROM peng_seeds WHERE version = ?1;

-- name: GetSeed :one
SELECT version, name, applied_at, duration_ms
FROM peng_seeds
WHERE version = ?1;

-- name: ListSeeds :many
SELECT version, name, applied_at, duration_ms
FROM peng_seeds
ORDER BY version ASC;
