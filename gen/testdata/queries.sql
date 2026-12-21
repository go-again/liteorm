-- name: GetUser :one
-- liteorm:result User
-- liteorm:arg id int64
SELECT id, name FROM users WHERE id = ?;

-- name: ListSince :many
-- liteorm:result User
-- liteorm:arg since time.Time
SELECT id, name FROM users WHERE created_at > $1;

-- name: CountUsers :one
-- liteorm:result int64
SELECT count(*) FROM users;

-- name: Names :many
-- liteorm:result string
SELECT name FROM users WHERE a = ? AND b = ?;

-- name: Touch :exec
UPDATE `users` SET n = n + 1;

-- name: Purge :execrows
DELETE FROM users WHERE gone = ?;

-- name: Run :execresult
DELETE FROM users;

-- name: Insert :execlastid
-- liteorm:arg type string
-- liteorm:arg res string
INSERT INTO users (type, res) VALUES (?, ?);
