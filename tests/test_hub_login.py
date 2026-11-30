import threading
import time

import pytest

import fake_hub
from app import database, hub, hub_people, models
from calendars import FUSSBALL
from helpers import ADMIN, add_calendar, bearer, login

COLOR = {"family_color": "#112233"}


def code(response):
    return response.json()["detail"]


def test_no_login_401_not_logged_in(client):
    response = client.get("/api/sources")
    assert response.status_code == 401 and code(response) == "not_logged_in"


def test_unknown_token_401(client):
    response = client.get("/api/sources", headers=bearer("tok-nobody"))
    assert response.status_code == 401


def test_child_403_parents_only(client, family_hub):
    family_hub.add("Lea", "CHILD")
    response = client.get("/api/sources", headers=login("Lea"))
    assert response.status_code == 403 and code(response) == "parents_only"


def test_parent_ok_and_person_row_has_hub_color(client, family_hub, db):
    family_hub.add("Mama", "PARENT", color="#e11d48")
    response = client.get("/api/me", headers=login("Mama"))
    assert response.status_code == 200 and response.json()["name"] == "Mama"
    row = db.query(models.Person).filter_by(name="Mama").one()
    assert row.color == "#e11d48" and row.is_active and row.hub_id is not None


def test_no_access_403(client, family_hub):
    family_hub.add("Gast", "PARENT", access=False)
    response = client.get("/api/sources", headers=login("Gast"))
    assert response.status_code == 403 and code(response) == "no_access"


def test_hub_down_503_hub_unavailable(client, family_hub):
    family_hub.down = True
    response = client.get("/api/sources", headers=login())
    assert response.status_code == 503 and code(response) == "hub_unavailable"


def test_cookie_change_without_header_403_csrf(client):
    client.cookies.set("hub_session", fake_hub.token(ADMIN))
    response = client.patch("/api/settings", json=COLOR)
    assert response.status_code == 403 and code(response) == "csrf"


def test_cookie_change_with_header_x_requested_with_planner_ok(client):
    client.cookies.set("hub_session", fake_hub.token(ADMIN))
    response = client.patch("/api/settings", json=COLOR, headers={"X-Requested-With": "planner"})
    assert response.status_code == 200


def test_cookie_read_needs_no_header(client):
    client.cookies.set("hub_session", fake_hub.token(ADMIN))
    assert client.get("/api/sources").status_code == 200


def test_person_dropped_by_hub_becomes_inactive(client, family_hub, db):
    family_hub.add("Noah", "CHILD")
    client.get("/api/sources", headers=login())
    family_hub.remove_access("Noah")
    client.get("/api/sources", headers=login())
    assert db.query(models.Person).filter_by(name="Noah").one().is_active is False


@pytest.mark.parametrize("change", ["rename", "role"])
def test_hub_changes_follow(client, family_hub, db, change):
    family_hub.add("Lea", "CHILD")
    client.get("/api/sources", headers=login())
    if change == "rename":
        family_hub.rename("Lea", "Lea M.")
        client.get("/api/sources", headers=login())
        assert db.query(models.Person).filter_by(name="Lea M.").count() == 1
    else:
        family_hub.set_role("Lea", "PARENT")
        assert client.get("/api/sources", headers=login("Lea")).status_code == 200


def test_unknown_hub_role_counts_as_child(client, family_hub):
    family_hub.add("Gast", role="GUEST")
    response = client.get("/api/sources", headers=login("Gast"))
    assert response.status_code == 403 and response.json()["detail"] == "parents_only"
    assert "Gast" in [p["name"] for p in client.get("/api/people", headers=login()).json()]


# App integration review 2026-11-07: someone who only opens the planner never opens the hub, which renews a login. In
# its last week the hub says so, and the settings page sends the browser through the hub once (frontend api.ts)
def test_a_login_in_its_last_week_is_renewed_through_the_hub(client, family_hub):
    assert "X-Hub-Renew" not in client.get("/api/me", headers=login()).headers
    family_hub.renewing.add(ADMIN)
    hub.client.forget()
    assert client.get("/api/me", headers=login()).headers["X-Hub-Renew"] == "1"


# App integration review 2026-11-07 (as in the budget app): the first requests of someone given access come together;
# the one that finds another refreshing waits for it instead of answering "no access"
def test_a_new_persons_requests_at_the_same_moment(client, family_hub):
    family_hub.add("Mama", "PARENT")
    with hub_people._lock:
        hub_people._running = True

    def the_other_request():
        time.sleep(0.2)
        with database.SessionLocal() as db:
            hub_people._apply(db, hub.client.fetch_people(hub.Login(fake_hub.token("Mama"))))
        with hub_people._lock:
            hub_people._running = False
            hub_people._lock.notify_all()

    other = threading.Thread(target=the_other_request)
    other.start()
    try:
        assert client.get("/api/me", headers=login("Mama")).status_code == 200
    finally:
        other.join()


def test_theme_change_in_the_hub_is_seen_at_once(client, family_hub):
    # A person picks another look in the hub and comes back: the login is asked anew, but the people list kept here
    # is younger than its refresh interval. Its stored theme must not win (light themes design 2026-11-29)
    from dataclasses import replace

    assert client.get("/api/me", headers=login()).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    hub.client.forget()
    assert client.get("/api/me", headers=login()).json()["theme"] == "pastel"


def test_colour_change_in_the_hub_is_seen_at_once(client, family_hub, db):
    # A person picks another colour in the hub and opens the planner: their calendars show it without waiting for the
    # people list's refresh interval (person colours design 2026-11-29). /api/me carries no colour, so the people
    # list and the calendars stand for it
    from dataclasses import replace

    assert client.get("/api/me", headers=login()).status_code == 200
    admin = db.query(models.Person).filter_by(name=ADMIN).one()
    add_calendar(db, FUSSBALL, person=admin)
    db.commit()
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], color="#e11d48")
    hub.client.forget()
    assert client.get("/api/me", headers=login()).status_code == 200
    assert [p["color"] for p in client.get("/api/people", headers=login()).json() if p["name"] == ADMIN] == ["#e11d48"]
    assert [c["color"] for c in client.get("/api/calendars").json()] == ["#e11d48"]


def test_a_colour_that_differs_during_an_outage_keeps_the_person_in(client, family_hub, db):
    # Same as for the theme: the login kept (or its grace answer) can lag behind the people kept here
    assert client.get("/api/me", headers=login()).status_code == 200
    db.query(models.Person).filter_by(name=ADMIN).one().color = "#e11d48"
    db.commit()
    family_hub.down = True
    assert client.get("/api/me", headers=login()).status_code == 200


def test_a_look_that_differs_during_an_outage_keeps_the_person_in(client, family_hub, db):
    # The login the client keeps (or its grace answer while the hub is down) may carry an older theme than the people
    # kept here: during an outage that must not turn into "hub can't be reached" (final review 2026-11-29)
    assert client.get("/api/me", headers=login()).status_code == 200
    db.query(models.Person).filter_by(name=ADMIN).one().theme = "pastel"
    db.commit()
    family_hub.down = True
    response = client.get("/api/me", headers=login())
    assert response.status_code == 200 and response.json()["theme"] == "pastel"


def test_a_look_the_kept_login_lags_behind_is_refreshed_once(client, family_hub, db, monkeypatch):
    # The people kept here already have the new theme, the login the client keeps (up to a minute, or its grace answer
    # during an outage) still the old one: one forced refresh can't settle that, so it isn't repeated on every request
    from dataclasses import replace

    assert client.get("/api/me", headers=login()).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    db.query(models.Person).filter_by(name=ADMIN).one().theme = "pastel"
    db.commit()
    calls = []
    real = hub.client.fetch_people
    monkeypatch.setattr(hub.client, "fetch_people", lambda login_: calls.append(1) or real(login_))
    for _ in range(3):
        assert client.get("/api/me", headers=login()).status_code == 200
    assert len(calls) <= 1


def test_a_colour_the_kept_login_lags_behind_is_refreshed_once(client, family_hub, db, monkeypatch):
    from dataclasses import replace

    assert client.get("/api/me", headers=login()).status_code == 200
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], color="#e11d48")
    db.query(models.Person).filter_by(name=ADMIN).one().color = "#e11d48"
    db.commit()
    calls = []
    real = hub.client.fetch_people
    monkeypatch.setattr(hub.client, "fetch_people", lambda login_: calls.append(1) or real(login_))
    for _ in range(3):
        assert client.get("/api/me", headers=login()).status_code == 200
    assert len(calls) <= 1


def test_a_look_set_back_is_seen_at_once(client, family_hub, db):
    # A parent changes the look A to B in the hub: the login the person keeps still says A, one refresh is forced.
    # When they pick A again themselves, that must be forced anew, not mistaken for the old A
    from dataclasses import replace

    assert client.get("/api/me", headers=login()).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    db.query(models.Person).filter_by(name=ADMIN).one().theme = "pastel"
    db.commit()
    assert client.get("/api/me", headers=login()).status_code == 200  # kept login lags: forced once
    hub.client.forget()
    assert client.get("/api/me", headers=login()).json()["theme"] == "pastel"  # login and people agree
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="aurora")
    hub.client.forget()
    assert client.get("/api/me", headers=login()).json()["theme"] == "aurora"


def test_a_colour_set_back_is_seen_at_once(client, family_hub, db):
    from dataclasses import replace

    before = "#112233"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], color=before)
    hub.client.forget()
    hub_people.forget()
    assert client.get("/api/me", headers=login()).status_code == 200
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], color="#e11d48")
    db.query(models.Person).filter_by(name=ADMIN).one().color = "#e11d48"
    db.commit()
    assert client.get("/api/me", headers=login()).status_code == 200  # kept login lags: forced once
    hub.client.forget()
    assert client.get("/api/me", headers=login()).status_code == 200  # login and people agree
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], color=before)
    hub.client.forget()
    assert client.get("/api/me", headers=login()).status_code == 200
    colours = [p["color"] for p in client.get("/api/people", headers=login()).json() if p["name"] == ADMIN]
    assert colours == [before]


def test_a_skipped_forced_refresh_is_tried_again(client, family_hub, monkeypatch):
    # Another refresh was running and may have fetched the people from before the change: the skipped, forced one
    # must not count as done
    from dataclasses import replace

    assert client.get("/api/me", headers=login()).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    hub.client.forget()
    real = hub_people.refresh
    skipped = []

    def refresh(db, login_, force=False):
        if force and not skipped:
            skipped.append(1)
            return False
        return real(db, login_, force)

    monkeypatch.setattr(hub_people, "refresh", refresh)
    assert client.get("/api/me", headers=login()).status_code == 200
    assert skipped
    assert client.get("/api/me", headers=login()).json()["theme"] == "pastel"


def test_two_logins_of_one_person_dont_take_turns(client, family_hub, monkeypatch):
    # Phone and tablet: the phone's login says the look the people kept here have, the tablet's kept login an older
    # one. The phone's requests must not make the tablet's force a hub call again each time, not even with the hub down
    from dataclasses import replace

    from app import auth

    assert client.get("/api/me", headers=login()).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    with database.SessionLocal() as db:
        db.query(models.Person).filter_by(name=ADMIN).one().theme = "pastel"
        db.commit()
    hub.client.forget()
    real_session = hub.client.session
    real_people = hub.client.fetch_people
    calls = []

    def as_admin(login_):
        return hub.Login(fake_hub.token(ADMIN)) if login_.token == "tablet-tok" else login_

    def session(login_):
        found = real_session(as_admin(login_))
        if login_.token == "tablet-tok":
            found = replace(found, person=replace(found.person, theme="aurora"))
        return found

    def fetch_people(login_):
        if login_.token == "tablet-tok":
            calls.append(1)
        return real_people(as_admin(login_))

    monkeypatch.setattr(hub.client, "session", session)
    monkeypatch.setattr(hub.client, "fetch_people", fetch_people)
    phone, tablet = bearer(fake_hub.token(ADMIN)), bearer("tablet-tok")
    for _ in range(6):
        assert client.get("/api/me", headers=phone).status_code == 200
        assert client.get("/api/me", headers=tablet).status_code == 200
    assert len(calls) <= 1
    auth._forced_for.clear()
    calls.clear()
    family_hub.down = True
    for _ in range(6):
        assert client.get("/api/me", headers=phone).status_code == 200
        assert client.get("/api/me", headers=tablet).status_code == 200
    assert len(calls) <= 1
