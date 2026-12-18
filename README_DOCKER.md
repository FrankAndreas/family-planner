# Deploying the family planner on a Synology NAS (or any Docker system)

The app runs as two containers from images on GitHub Container Registry (GHCR):

- **backend** (`ghcr.io/frankandreas/family-planner/backend`): the API and the calendar sync, with the SQLite database
  and its backups in `./data`
- **frontend** (`ghcr.io/frankandreas/family-planner/frontend`): nginx serving the app on port 8080 inside the
  container, forwarding `/api` to the backend

It sits next to the other family apps on one NAS (budget 8081, job tracking 8082, chores 8084, meal planner 8085,
hub 8086, planner **8090**). The DS720+ is x86-64; the images are linux/amd64. The backend is capped at 256 MB and uses
about 80 MB.

## Prerequisites

- A Synology NAS with **Container Manager** (DSM 7.2 or later) and SSH access.
- The family hub (FrankAndreas/family-hub) running, with HTTPS at home (`https://home.local.<domain>`).
- If the repository or its packages are private, a GitHub token with `read:packages` (`sudo docker login ghcr.io`).

## Installation

1. **Choose the user the app runs as:** the DSM user of the other family apps, e.g. `id familyapps` →
   `uid=1031 gid=100`. Without one, the image's own user (999:999).
2. **Prepare the folder** `/volume1/docker/family-planner`, upload `docker-compose.yml` into it **renamed to
   `compose.yaml`**, and create the data folder for that user:
   ```bash
   cd /volume1/docker/family-planner
   sudo mkdir -p data secrets
   sudo chown -R 1031:100 data
   ```
3. **Make the encryption key.** The calendar credentials are encrypted with it:
   ```bash
   head -c 32 /dev/urandom | base64 | sudo tee secrets/enc_key > /dev/null
   sudo chown 1031:100 secrets/enc_key && sudo chmod 400 secrets/enc_key
   sudo cat secrets/enc_key    # copy it into your password manager
   ```
   **Keep a copy outside the NAS.** Without it, a restored database can't read its stored addresses and passwords
   (each source then shows "Der gespeicherte Zugang lässt sich nicht lesen" until it is entered again). Without the
   file the backend doesn't start, and its log says why.
4. **Create `.env`:**
   ```bash
   printf 'PUID=1031\nPGID=100\nPORT=8090\nHUB_URL=http://<NAS_IP>:8086\nHUB_PUBLIC_URL=https://home.local.<domain>\nHUB_APP_KEY=kalender\nALLOWED_HOSTS=kalender.local.<domain>,<NAS_IP>\n' | sudo tee .env
   sudo chmod 600 .env
   ```
   `HUB_APP_KEY` is the planner's key in the family hub: the hub tile's **App-Schlüssel** must be exactly the same
   (see "The family hub" below). `ALLOWED_HOSTS` lists the names the planner answers under. Any other name gets nothing, so a web page opened at
   home can't point a name of its own at the NAS and read the calendar (the wall needs no login). The NAS IP is there
   for the family hub's wall, which asks the planner for today's and tomorrow's events by it
   ([family-hub#18](https://github.com/FrankAndreas/family-hub/issues/18)); an IP can't be pointed elsewhere, so the
   guard stays.
5. **Start it:** `sudo docker-compose pull && sudo docker-compose up -d` (or as a Project in Container Manager).

## HTTPS at home (needed)

The family hub's login cookie only reaches addresses under `local.<domain>`, so the planner needs one too:

1. **DNS:** `kalender.local.<domain>` points to the NAS's LAN IP (give the NAS a fixed IP in the router).
2. **Control Panel → Login Portal → Advanced → Reverse Proxy → Create:** source HTTPS, `kalender.local.<domain>`,
   port 443, **Enable HSTS**; destination HTTP, `localhost`, port 8090.
3. **Certificate:** the `*.local.<domain>` certificate the hub uses covers it (Control Panel → Security → Certificate →
   Settings: assign it to the new entry).

**Never** add a Cloudflare tunnel route or a router port forward for the planner: it is for the home network only, and
answers nothing that comes through the tunnel.

## The family hub

In the hub's **Einstellungen → Apps**, add a tile for the planner:

- **Adresse:** `https://kalender.local.<domain>`
- **App-Schlüssel:** `kalender`, exactly the value of `HUB_APP_KEY` in the planner's `.env`. The planner asks the hub
  "may this person use the app `kalender`?", and the hub answers yes only for the tile with that key.
- **Personen:** tick everyone. Only the people ticked here appear in the planner (to give calendars to), and only the
  ticked parents can open its settings.

Viewing needs no login; only parents open the settings, after logging in at the hub. People, their colours and
languages come from the hub.

**"Du hast keinen Zugang zum Familienkalender"** in the settings, even as a parent, means the hub found no tile for the
planner's key, or you aren't ticked on it. Check that the tile's App-Schlüssel and `HUB_APP_KEY` are the same (a
change to `.env` needs `sudo docker-compose up -d backend`), and that you are ticked. The planner remembers the hub's
answer for about a minute, so reload once more after that.

## Adding calendars

Open **⚙ Einstellungen → Quelle hinzufügen** as a parent.

- **Google:** Google Calendar on the web → Settings → the calendar → **Integrate calendar** → **Secret address in iCal
  format**. Paste it in. It is a password: anyone with it sees every event. Resetting it in Google stops the old one.
  It exists only for calendars you own or can manage.
- **iCloud:** account.apple.com → **Sign-In and Security** → **App-Specific Passwords** → create one for the planner.
  Enter the Apple ID and that password (the normal Apple ID password is refused). Then tick the calendars to show; a
  calendar someone else shared is read through the Apple ID that accepted the share.

Then say whose each calendar is (or "Familie"). Each source shows when it last updated, and in words what went wrong;
a failing source keeps its last events, and the wall shows a small ⚠.

## The wall iPad

1. Safari → `https://kalender.local.<domain>/display` → **Share → Add to Home Screen**, so it opens full screen.
2. **Settings → Display & Brightness → Auto-Lock: Never**; keep it on power.
3. **Settings → Accessibility → Guided Access**, to keep it on the planner.

Later a Raspberry Pi with a touch screen: Chromium in kiosk mode on the same `/display` address.

**When the NAS is off** (an update, a restart, a power cut): leave the iPad on the page. It keeps showing the last
loaded week with "zuletzt aktualisiert HH:MM" and picks up again by itself once the NAS answers. Once a night, around
03:00, the wall reloads itself to get a new version, but only when the NAS answers, so it never ends up on Safari's
error page.

## Updating, backups, restore

- **Update:** automatically with `nas-update.sh` (below), or by hand: `sudo docker-compose pull && sudo docker-compose
  up -d`. Migrations run at start, after an automatic backup (`data/backups/planner-before-migration-*.db`).
- **Backups:** every night after 03:00 to `data/backups/planner-nightly-*.db`, the newest 14 kept. Hyper Backup on
  `docker/family-planner` covers them.
- **Restore:** `compose.yaml` + `.env` + `secrets/enc_key` + the `data` folder, on any Docker host.

## Automatic updates

`scripts/nas-update.sh` works as in the other family apps: it pulls the images and, if there is a new one, backs up
the database to `db-backups/`, keeps the old images as `:previous`, restarts and waits until the backend is healthy
(`logs/update.log`).

1. Copy `scripts/nas-update.sh` into `/volume1/docker/family-planner` and make it executable (or let
   `scripts/deploy-nas.sh` upload it):
   ```bash
   sudo chmod +x /volume1/docker/family-planner/nas-update.sh
   sudo /volume1/docker/family-planner/nas-update.sh     # should end with "Up to date" or "Update complete"
   ```
2. **Control Panel → Task Scheduler → Create → Scheduled Task → User-defined script**: user **root**, daily a few
   minutes apart from the other apps (not at 03:00, when the planner makes its own nightly backup), command
   `bash /volume1/docker/family-planner/nas-update.sh`.

To deploy right away from your computer:
```bash
cp .deploy.env.example .deploy.env   # once; then set NAS_HOST and NAS_DIR
scripts/deploy-nas.sh
```

### Rolling back an update

`nas-update.sh` rolls back by itself if the new version doesn't get healthy, and finishes or undoes an update that was cut
off (a power cut). Only when it says "THE ROLLBACK FAILED TOO", or leaves `db-backups/UNDO-FAILED.txt`, is it done by
hand: it names the backup and the images from before. First **disable the scheduled task**, otherwise the next night
installs the same version again. Then, with the image names it gives (or `:previous`; after the switch to Go the kept
image is `backend-go:previous`, so use `backend-go` in the first line below):

```bash
cd /volume1/docker/family-planner
sudo docker tag ghcr.io/frankandreas/family-planner/backend:previous ghcr.io/frankandreas/family-planner/backend:latest
# or, after the switch to Go: ghcr.io/frankandreas/family-planner/backend-go:previous → …/backend-go:latest
sudo docker tag ghcr.io/frankandreas/family-planner/frontend:previous ghcr.io/frankandreas/family-planner/frontend:latest
sudo docker stop planner-backend
# Only if the new version changed the database: put the backup from before the update back
# The backup is unpacked next to the database and replaces it only if it is whole: after an
# error from gunzip the database is as it was; take an older backup then. Files that a killed
# container left beside the database go too: SQLite would apply them to the restored one.
sudo sh -c 'cp -p data/planner.db data/restored.db &&
    gunzip -c db-backups/planner-YYYYMMDD-HHMMSS.sqlite.gz > data/restored.db &&
    rm -f data/planner.db-journal data/planner.db-wal data/planner.db-shm &&
    mv data/restored.db data/planner.db'
sudo docker-compose up -d backend frontend
```

## Trying the Go backend

The planner's backend exists twice: Python (`…/backend`) and Go (`…/backend-go`). Same API, same database file, same
`compose.yaml` but for three lines. The switch is one step, and it is **one way**: the first start of Go moves the
database to schema version `0003` (it first makes the backup `data/backups/planner-before-migration-*.db`, then deletes the
stored events, which the first sync fetches again within 5 minutes; sources, calendars, people and settings stay). Python
doesn't know `0003` and doesn't start on it. The way back is that backup ("The way back" below).

### The switch

1. **Merge** the pull request, wait until `main` is green and the image `ghcr.io/frankandreas/family-planner/backend-go`
   is published, and make the package **public** (GitHub → Packages → backend-go → Package settings), or the NAS can't pull it.
2. **Edit `compose.yaml` on the NAS once.** Three changes in the `backend` part; the frontend and everything else stay.
   Also check that the `backend` part has `stop_grace_period: 40s` (the repository's file has it): Go lets a running sync
   finish for up to 30 s, and Docker's 10 s would kill it:
   ```yaml
       image: ghcr.io/frankandreas/family-planner/backend-go:latest
   ```
   ```yaml
         test: [ "CMD-SHELL", "planner healthcheck 2>/dev/null || python3 -c 'import urllib.request; urllib.request.urlopen(\"http://localhost:8000/health\")' 2>/dev/null || exit 1" ]
   ```
   (this one fits both backends) and, in the list under `environment`:
   ```yaml
         - GOMEMLIMIT=64MiB
   ```
3. **Run `scripts/deploy-nas.sh` from the laptop.** It uploads the current `nas-update.sh`, runs it, and shows the result:
   the script pulls `backend-go`, backs up the database through the Python backend that still runs, stops it, installs
   Go and waits until it is healthy. It should end with "Update complete, backend healthy". If Go doesn't get healthy
   within 5 minutes, the script puts Python and the database back by itself and ends with "rolled back to the previous
   version, which is healthy"; `logs/update.log` says why. **After such a rollback** put the old image line back
   (`…/backend:latest`) or disable the scheduled task until Go is fixed: the file still names `backend-go`, so every night
   the script would pull Go again, fail and roll back, with about 5 minutes without the wall and a failure mail.

**Never use `docker compose up` for the switch**: it starts Go without the backup from just before and without the
rollback. Let the script do it.

### The checklist

- The wall (`/display`) and the settings at home: events show, a parent can log in and open the settings (everyone may
  have to log in again once).
- **Jetzt aktualisieren** for each source: every source says "last updated" with the time now, and its events are back on
  the wall (until the first sync they are gone, as said above).
- `stop_grace_period: 40s` is in `compose.yaml` (`sudo docker inspect -f '{{.HostConfig.StopTimeout}}' planner-backend`
  says 40 after the switch).
- Memory: `sudo docker stats --no-stream planner-backend` (about 20 MiB at rest; the Python one used 80 MB).
- The next morning: `logs/update.log` ends with "Up to date", and `data/backups` has the nightly
  `planner-nightly-*.db` (made around 03:00).

### The way back

Only if Go can't stay. **What was entered under Go (sources, calendars, settings) is lost then**: the database goes back
to what it was at the switch. The events come back with Python's first sync.

1. Disable the scheduled task, so it doesn't install Go again at night.
2. In `compose.yaml` put the image line back to `ghcr.io/frankandreas/family-planner/backend:latest` (the healthcheck
   line fits both).
3. Stop the backend and put the backup from before the move in place of the database. `ls -l data/backups/` shows the
   `planner-before-migration-*.db`: take the **oldest one from the day of the switch** (`logs/update.log` says when). Every
   one made later is a copy of Go's `0003` database, written by Python's refused starts, and Python can't use it: taken
   by mistake, it is refused again and again (and `restart: unless-stopped` makes a new copy at each start). The copy keeps
   the database's owner, and what Go left (with its `-wal` and `-shm` files, if there are) is kept as `data/planner-go.db*`:
   ```bash
   cd /volume1/docker/family-planner
   sudo docker stop planner-backend
   sudo sh -c 'cp -p data/planner.db data/planner-go.db &&
       for e in -wal -shm; do [ ! -e data/planner.db$e ] || cp -p data/planner.db$e data/planner-go.db$e; done &&
       cp -p data/planner.db data/restored.db &&
       cat data/backups/planner-before-migration-YYYYMMDD-HHMMSS.db > data/restored.db &&
       rm -f data/planner.db-journal data/planner.db-wal data/planner.db-shm &&
       mv data/restored.db data/planner.db'
   ```
4. **Pull Python first**, as the local `backend:latest` may be Go (an earlier rollback of the script retags it) or an old
   Python, then start it and enable the task again:
   ```bash
   sudo docker-compose pull backend
   sudo docker-compose up -d backend frontend && sudo docker-compose restart frontend
   sudo docker exec planner-backend python3 -V     # answers: it is Python
   sudo docker exec planner-backend which planner  # prints nothing: no Go in it
   ```

Do not just change the image line and run `nas-update.sh`: it tries, sees Python fail on schema `0003`, puts Go back and
says so in the log ("WARNING: The Go backend has moved the database to schema 0003 …").

## How fast changes arrive

Every source is read every 5 minutes. Google may serve its secret-address feed with a delay of its own; measured on
the NAS after deploying: _not measured yet_.
