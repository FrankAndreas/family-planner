-- The schema at version 0002, as the Alembic migrations of the Python backend left it: existing databases have
-- exactly this. A new database gets it, then the step to 0003 (db.go). Made by testdata/python-schema.py
-- (deleted with the Python backend; at 62b05cd).
CREATE TABLE alembic_version (
	version_num VARCHAR(32) NOT NULL, 
	CONSTRAINT alembic_version_pkc PRIMARY KEY (version_num)
);
CREATE TABLE people (
	id INTEGER NOT NULL, 
	hub_id INTEGER NOT NULL, 
	name VARCHAR(50) NOT NULL, 
	role VARCHAR(6) NOT NULL, 
	color VARCHAR(7), 
	language VARCHAR(2), 
	is_active BOOLEAN NOT NULL, theme VARCHAR(20), 
	CONSTRAINT pk_people PRIMARY KEY (id), 
	CONSTRAINT uq_people_hub_id UNIQUE (hub_id)
);
CREATE TABLE sources (
	id INTEGER NOT NULL, 
	kind VARCHAR(20) NOT NULL, 
	name VARCHAR(100) NOT NULL, 
	credential TEXT NOT NULL, 
	base_url VARCHAR(500), 
	content_hash VARCHAR(64), 
	last_success_at DATETIME, 
	last_error VARCHAR(40), 
	last_error_at DATETIME, 
	CONSTRAINT pk_sources PRIMARY KEY (id)
);
CREATE TABLE calendars (
	id INTEGER NOT NULL, 
	source_id INTEGER NOT NULL, 
	remote_id VARCHAR(500) NOT NULL, 
	name VARCHAR(200) NOT NULL, 
	ctag VARCHAR(200), 
	person_id INTEGER, 
	color VARCHAR(7), 
	visible BOOLEAN NOT NULL, 
	enabled BOOLEAN NOT NULL, 
	CONSTRAINT pk_calendars PRIMARY KEY (id), 
	CONSTRAINT uq_calendars_source_id UNIQUE (source_id, remote_id), 
	CONSTRAINT fk_calendars_source_id_sources FOREIGN KEY(source_id) REFERENCES sources (id) ON DELETE CASCADE, 
	CONSTRAINT fk_calendars_person_id_people FOREIGN KEY(person_id) REFERENCES people (id) ON DELETE SET NULL
);
CREATE TABLE series (
	id INTEGER NOT NULL, 
	calendar_id INTEGER NOT NULL, 
	uid VARCHAR(500) NOT NULL, 
	ics TEXT NOT NULL, 
	first_start DATETIME NOT NULL, 
	last_end DATETIME, 
	href VARCHAR(500), 
	etag VARCHAR(200), 
	CONSTRAINT pk_series PRIMARY KEY (id), 
	CONSTRAINT uq_series_calendar_id UNIQUE (calendar_id, uid), 
	CONSTRAINT fk_series_calendar_id_calendars FOREIGN KEY(calendar_id) REFERENCES calendars (id) ON DELETE CASCADE
);
CREATE INDEX ix_series_calendar_start ON series (calendar_id, first_start);
CREATE TABLE settings (
	id INTEGER NOT NULL, 
	family_color VARCHAR(7) NOT NULL, wall_theme VARCHAR(20), 
	CONSTRAINT pk_settings PRIMARY KEY (id)
);
