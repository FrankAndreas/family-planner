-- name: ScreenCalendars :many
-- What the wall lists: every enabled calendar with its person (if any, active or not) and how its source is doing
SELECT c.id, c.name, c.color AS own_color, c.visible, s.last_error, s.last_success_at,
       p.id AS person_id, p.name AS person_name, p.color AS person_color, p.is_active AS person_is_active
FROM calendars c
JOIN sources s ON s.id = c.source_id
LEFT JOIN people p ON p.id = c.person_id
WHERE c.enabled = 1
ORDER BY c.name, c.id;

-- name: SeriesInRange :many
-- The series of visible calendars that may have an occurrence in [begin, finish) (UTC); the end of one that repeats
-- without an end is NULL
SELECT s.calendar_id, s.ics
FROM series s
JOIN calendars c ON c.id = s.calendar_id
WHERE c.visible = 1 AND c.enabled = 1
  AND s.first_start < sqlc.arg(finish)
  AND (s.last_end IS NULL OR s.last_end >= sqlc.arg(begin))
ORDER BY s.id;
