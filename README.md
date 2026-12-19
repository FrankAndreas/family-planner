# family-planner

The family calendar on the wall: the family's Google and iCloud calendars in one week view on an iPad, coloured by
person, and the same calendar on everyone's phone. Self-hosted on a NAS next to the other family apps (family-hub,
family-chore, family-meal-planner, ...), same stack and look. German by default, English as well.

- **One calendar from several:** 2–4 Google calendars through their secret iCal address and 1–2 iCloud accounts
  through CalDAV (app-specific password). Each calendar belongs to a family member (their colour from the hub) or to
  "Familie". An invite that is in two calendars shows once, with both colours.
- **On the wall:** the week, Monday to Sunday, all-day events on top, a line at the current time. Day, 3 days, month
  and agenda are a tap away; after 3 minutes untouched it goes back to this week. No login to look.
- **On the phone:** the same address opens on the agenda: today and the coming two weeks.
- **Read-only:** v1 shows events, it doesn't create or change them.
- **Up to date:** every source is read every 5 minutes; a change in Google or iCloud reaches the wall within about
  10 minutes (Google's feed itself may lag behind).
- **Settings for parents:** add and remove sources, say whose each calendar is, colours, shown or hidden, and see when
  each source last updated. The login is the family hub's, asked through family-hub's client package
  (the hub client of family-hub's Go module, `github.com/frankandreas/family-hub/go` in `backend/go.mod`); a login in its
  last week is renewed by one trip through the hub.
- **Credentials stay secret:** secret addresses and app passwords are encrypted (AES-256-GCM) with a key of your own,
  never logged and never sent to a browser.
- **Home only:** the planner answers nothing that comes through the Cloudflare tunnel.

Chores, meals and shopping lists live in family-chore and family-meal-planner; clock, weather and the photo frame come
to the family hub ([family-hub#18](https://github.com/FrankAndreas/family-hub/issues/18)).

Design: [docs/superpowers/specs/2026-11-05-family-planner-design.md](docs/superpowers/specs/2026-11-05-family-planner-design.md).
Running it on the NAS: [README_DOCKER.md](README_DOCKER.md).

## Development

```bash
# The backend is Go and runs in Docker (scripts/go-dev.sh: a dev container; nothing is installed on the host)
scripts/go-dev.sh go test ./...       # backend tests (also: go vet ./..., sqlc generate)
mkdir -p secrets && head -c 32 /dev/urandom | base64 > secrets/enc_key
ENC_KEY_FILE=../secrets/enc_key scripts/dev-backend.sh   # API on 127.0.0.1:8000, logins from a hub on :8086
cd frontend && npm install && npm run dev               # app on :5173, /api forwarded to :8000
cd frontend && npm run lint && npm test                 # frontend checks
# Browser tests: the hub runs from its Docker image (HUB_IMAGE, default ghcr.io/frankandreas/family-hub/backend:latest;
# docker pull it for a newer hub), the backend from the image built here (PLANNER_IMAGE to use another)
docker build -t family-planner-backend:local backend
cd e2e && npm install && npm test
# The update script with real containers (about 20 minutes; scripts/test-nas-update.sh says more)
scripts/test-nas-update.sh
```

The repository is public: tests and docs use invented people and placeholders (`<domain>`, `<NAS_IP>`), never a real
calendar address.

## Pre-commit checks

`.githooks/pre-commit` runs the fast checks CI runs (lint, types) for the parts a commit touches. `npm install` in `frontend/` enables it; or once per clone: `git config core.hooksPath .githooks`. Skip once with `git commit --no-verify`.

## License

MIT, see [LICENSE](LICENSE).
