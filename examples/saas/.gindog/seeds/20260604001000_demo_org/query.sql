-- Queries used by the demo_org seed.

-- name: CreateDemoOrg :one
INSERT INTO orgs (slug, name) VALUES ($1, $2) RETURNING *;

-- name: CreateDemoUser :one
INSERT INTO users (org_id, email, name, password_hash, role)
VALUES ($1, $2, $3, $4, $5) RETURNING *;
