-- name: CreateUser :one
INSERT INTO users (username, display_name, role, invited_by, created_at, avatar_hue, kratos_id)
VALUES (?, ?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: GetUserByID :one
SELECT * FROM users WHERE id = ?;

-- Case-insensitive: users.username is COLLATE NOCASE.
-- name: GetUserByUsername :one
SELECT * FROM users WHERE username = ?;

-- name: UpdateUserProfile :exec
UPDATE users SET display_name = ?, locale = ?, theme = ?, avatar_hue = ?, hide_obscure = ? WHERE id = ?;
