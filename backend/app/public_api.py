"""What the screens read, without a login (home only: main.py refuses requests from outside)."""

from datetime import date, datetime

from fastapi import APIRouter, Depends, Query, status
from sqlalchemy import func
from sqlalchemy.orm import Session

from . import config, database, hub, models, occurrences
from .errors import api_error
from .settings_store import get_settings, wall_theme

router = APIRouter()

MAX_DAYS = 62
# The hub shows a person without a colour in this one (copies: frontend/src/calendar/colors.ts, family-hub frontend/src/person.ts)
DEFAULT_PERSON_COLOR = "#64748b"


@router.get("/events")
def events(start: date = Query(alias="from"), end: date = Query(alias="to"), db: Session = Depends(database.get_db)):
    if end <= start:
        raise api_error(status.HTTP_422_UNPROCESSABLE_CONTENT, "bad_range")
    if (end - start).days > MAX_DAYS:
        raise api_error(status.HTTP_422_UNPROCESSABLE_CONTENT, "range_too_long")
    return occurrences.between(db, start, end)


def calendar_color(calendar: models.Calendar, family_color: str) -> str:
    """The person's colour from the hub (a person has one colour in every app), else its own, else the family colour.

    The stored own colour of a person's calendar stays unused, so it comes back when the calendar goes back to "Familie".
    """
    person = calendar.person if calendar.person is not None and calendar.person.is_active else None
    if person is not None:
        return person.color or DEFAULT_PERSON_COLOR
    return calendar.color or family_color


@router.get("/calendars")
def calendars(db: Session = Depends(database.get_db)):
    family_color = get_settings(db).family_color
    rows = (
        db.query(models.Calendar)
        .filter(models.Calendar.enabled.is_(True))
        .order_by(models.Calendar.name, models.Calendar.id)
        .all()
    )
    found = []
    for calendar in rows:
        person = calendar.person if calendar.person is not None and calendar.person.is_active else None
        found.append(
            {
                "id": calendar.id,
                "name": calendar.name,
                "color": calendar_color(calendar, family_color),
                "person": {"id": person.id, "name": person.name} if person is not None else None,
                "visible": calendar.visible,
                "ok": calendar.source.last_error is None,
                "last_success_at": calendar.source.last_success_at,
            }
        )
    return found


@router.get("/config")
def public_config(db: Session = Depends(database.get_db)):
    # max() comes back as SQLite's text, past the column's type
    synced = db.query(func.max(models.Source.last_success_at)).scalar()
    if isinstance(synced, str):
        synced = datetime.fromisoformat(synced)
    synced = models.as_utc(synced)
    settings = get_settings(db)
    return {
        "language": config.default_language(),
        "family_color": settings.family_color,
        # The wall's look (themes 2026-11-28): it has no login, a parent picks it in the settings
        "wall_theme": wall_theme(settings),
        "synced_at": synced,
    }


@router.get("/hub")
def hub_links():
    """Where browsers log in (the family hub at home) and out (the hub's logout ends it for every family app)."""
    return {"login_url": hub.client.public_url(), "logout_url": f"{hub.client.public_url()}/logout"}
