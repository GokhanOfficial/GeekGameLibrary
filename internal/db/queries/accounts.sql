-- Store accounts, their sealed credentials and in-flight link flows.

-- name: AcctListByUser :many
SELECT * FROM store_accounts WHERE user_id = ? ORDER BY id;

-- name: AcctGet :one
SELECT * FROM store_accounts WHERE id = ?;

-- name: AcctGetForUser :one
SELECT * FROM store_accounts WHERE id = ? AND user_id = ?;

-- name: AcctGetByExternal :one
SELECT * FROM store_accounts WHERE store = ? AND external_id = ?;

-- name: AcctInsert :one
INSERT INTO store_accounts (user_id, store, external_id, display_name, next_sync_at, created_at)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING id;

-- Re-linking an account the same user already has: refresh the name and
-- clear any failure state so the next sync starts clean.
-- name: AcctRelink :exec
UPDATE store_accounts
SET display_name = ?, status = 'ok', status_code = NULL, last_error = NULL, next_sync_at = ?
WHERE id = ?;

-- Deleting the account cascades to its credentials and ownerships.
-- name: AcctDelete :execrows
DELETE FROM store_accounts WHERE id = ? AND user_id = ?;

-- Starts the manual-sync cooldown. Zero rows means the cooldown is still
-- running (or the account is not the caller's).
-- name: AcctStartManualSync :execrows
UPDATE store_accounts
SET manual_sync_after = sqlc.arg(cooldown_end)
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id)
  AND (manual_sync_after IS NULL OR manual_sync_after <= sqlc.arg(now));

-- Makes an account due immediately after its credentials changed. Clears any
-- failure state like AcctRelink: the scheduler skips needs_reauth accounts.
-- name: AcctScheduleNow :exec
UPDATE store_accounts
SET status = 'ok', status_code = NULL, last_error = NULL, next_sync_at = ?
WHERE id = ?;

-- name: AcctAdminList :many
SELECT a.id, a.user_id, u.username, u.display_name AS user_display_name, a.store,
       a.display_name, a.status, a.status_code, a.last_error, a.last_sync_at,
       a.last_success_at, a.next_sync_at, a.item_count
FROM store_accounts a
JOIN users u ON u.id = a.user_id
ORDER BY a.id;

-- name: CredGet :one
SELECT * FROM store_credentials WHERE account_id = ?;

-- name: CredInsert :exec
INSERT INTO store_credentials (account_id, ciphertext, key_version, expires_at, updated_at)
VALUES (?, ?, ?, ?, ?);

-- name: CredUpdate :execrows
UPDATE store_credentials
SET ciphertext = ?, key_version = ?, expires_at = ?, updated_at = ?
WHERE account_id = ?;

-- Stores credentials a store rotated during a sync. No row changes when they
-- were replaced since the sync read them (a re-link): the new ones win.
-- name: CredRotate :execrows
UPDATE store_credentials
SET ciphertext = sqlc.arg(ciphertext), key_version = sqlc.arg(key_version),
    expires_at = sqlc.arg(expires_at), updated_at = sqlc.arg(updated_at)
WHERE account_id = sqlc.arg(account_id) AND ciphertext = sqlc.arg(previous);

-- name: PendingInsert :one
INSERT INTO pending_auth (token_hash, user_id, store, expires_at, created_at)
VALUES (?, ?, ?, ?, ?)
RETURNING id;

-- name: PendingSetCiphertext :exec
UPDATE pending_auth SET ciphertext = ? WHERE id = ?;

-- A user has one open flow per store; starting another replaces it.
-- name: PendingDeleteForUserStore :exec
DELETE FROM pending_auth WHERE user_id = ? AND store = ?;

-- name: PendingGetByHash :one
SELECT * FROM pending_auth WHERE token_hash = ?;

-- Single-use claim: the row is gone once this returns it.
-- name: PendingClaimByHash :one
DELETE FROM pending_auth WHERE token_hash = ? RETURNING *;

-- name: PendingDelete :exec
DELETE FROM pending_auth WHERE id = ?;
