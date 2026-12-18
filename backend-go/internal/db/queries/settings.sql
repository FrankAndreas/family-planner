-- name: EnsureSettings :exec
-- The single settings row (id 1), made on first use; a row another request made first is left as it is
INSERT INTO settings (id, family_color) VALUES (1, '#7c3aed') ON CONFLICT (id) DO NOTHING;

-- name: GetSettings :one
SELECT * FROM settings WHERE id = 1;

-- name: UpdateSettings :exec
UPDATE settings SET family_color = ?, wall_theme = ? WHERE id = 1;
