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
