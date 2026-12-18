-- name: ActivePersonByHubID :one
SELECT * FROM people WHERE hub_id = ? AND is_active = 1 LIMIT 1;

-- name: AllPeople :many
SELECT * FROM people ORDER BY id;

-- name: InsertPerson :exec
INSERT INTO people (hub_id, name, role, color, language, theme, is_active) VALUES (?, ?, ?, ?, ?, ?, 1);

-- name: UpdatePersonFromHub :exec
UPDATE people SET name = ?, role = ?, color = ?, language = ?, theme = ?, is_active = 1 WHERE id = ?;

-- name: HidePerson :exec
-- The hub no longer lists the person: their calendars count as "Familie" until a parent maps them again
UPDATE people SET is_active = 0 WHERE id = ?;

-- name: GetPerson :one
SELECT * FROM people WHERE id = ?;

-- name: ActivePeopleByName :many
SELECT * FROM people WHERE is_active = 1 ORDER BY name;
