-- name: SourceIDs :many
SELECT id FROM sources ORDER BY id;

-- name: GetSource :one
SELECT * FROM sources WHERE id = ?;

-- name: CalendarsOfSource :many
SELECT * FROM calendars WHERE source_id = ? ORDER BY id;

-- name: SetSourceBaseURL :exec
UPDATE sources SET base_url = ? WHERE id = ?;

-- name: SetSourceContentHash :exec
UPDATE sources SET content_hash = ? WHERE id = ?;

-- name: SetSourceSuccess :exec
UPDATE sources SET last_success_at = ?, last_error = NULL, last_error_at = NULL WHERE id = ?;

-- name: SetSourceError :exec
UPDATE sources SET last_error = ?, last_error_at = ? WHERE id = ?;

-- name: InsertCalendar :one
-- A calendar the sync found: visible, and enabled as the caller says (iCloud calendars wait for a parent's tick)
INSERT INTO calendars (source_id, remote_id, name, ctag, visible, enabled) VALUES (?, ?, ?, ?, 1, ?) RETURNING id;

-- name: DeleteCalendar :exec
DELETE FROM calendars WHERE id = ?;

-- name: SetCalendarName :exec
UPDATE calendars SET name = ? WHERE id = ?;

-- name: SetCalendarCtag :exec
UPDATE calendars SET ctag = ? WHERE id = ?;

-- name: DeleteSeriesOfCalendar :exec
DELETE FROM series WHERE calendar_id = ?;

-- name: InsertSeries :exec
INSERT INTO series (calendar_id, uid, ics, first_start, last_end, href, etag) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: AllSources :many
SELECT * FROM sources ORDER BY name, id;

-- name: InsertSource :one
INSERT INTO sources (kind, name, credential, base_url, last_success_at) VALUES (?, ?, ?, ?, ?) RETURNING id;

-- name: SetSourceName :exec
UPDATE sources SET name = ? WHERE id = ?;

-- name: SetSourceAddress :exec
-- A Google source's new address: its feed is read anew
UPDATE sources SET credential = ?, content_hash = NULL WHERE id = ?;

-- name: SetSourceLogin :exec
-- An iCloud source's new login, and the calendar home it was tried against
UPDATE sources SET credential = ?, base_url = ? WHERE id = ?;

-- name: DeleteSource :execrows
-- Its calendars and their series go with it (the foreign keys cascade)
DELETE FROM sources WHERE id = ?;

-- name: SetCalendarNamesOfSource :exec
UPDATE calendars SET name = ? WHERE source_id = ?;

-- name: GetCalendar :one
SELECT * FROM calendars WHERE id = ?;

-- name: UpdateCalendar :exec
UPDATE calendars SET person_id = ?, color = ?, visible = ?, enabled = ? WHERE id = ?;

-- name: LastSuccessOfAnySource :one
-- SQLite's text, past the column's type
SELECT MAX(last_success_at) AS last_success_at FROM sources;
