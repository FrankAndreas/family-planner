# Light themes, step 2: family-planner – Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The planner offers and shows Aurora, Light and Pastel (a parent's own look in Settings, the family's on the
wall), "today" is a filled orange circle with the day number, and the deferred theme issues of the migration are fixed.

**Architecture:** `family-hub-theme` 1.1.0 brings the themes; the backend's `config.THEMES` gains them (a test keeps it
equal to the package's list). Components stay on roles; the only component change is the "today" marker
(`bg-accent-2 text-page`, circle) and the "now" line (`bg-accent-2`). The wall re-reads `/api/config` on its data
refresh, so a new wall theme arrives without a reload. The person's theme in `/api/me` comes from the hub's people
list (refreshed every 60 s); a login whose hub person has another theme than the stored row forces a refresh, as role
and name already do.

**Tech Stack:** React 19 + Vite + Tailwind v4, FastAPI, pytest, vitest, Playwright + axe.

**Spec:** `family-hub/docs/superpowers/specs/2026-11-29-light-themes-design.md`.

## Global Constraints

- Package URL: `https://github.com/FrankAndreas/family-hub/releases/download/theme-v1.1.0/family-hub-theme-1.1.0.tgz`.
- Theme ids `aurora`, `light`, `pastel`; names de Aurora/Hell/Pastell, en Aurora/Light/Pastel.
- "Today": filled circle, `bg-accent-2`, number bold `text-page`, in all three themes; no other layout change.
- Text on solid fills `text-page`; fields get a 2px `accent` focus ring (`focus:ring-2 focus:ring-accent`) as in the hub.
- WCAG AA; axe on every page in every theme. Public repo: invented names only.
- PR title in Conventional Commits; the user merges.

## Review Focus

1. A parent changes the wall theme while the wall is open on the kitchen tablet: the wall follows within one refresh,
   without a reload, and an open event dialog is not disturbed — Task 3 e2e.
2. A parent switches their own theme in the hub and opens the planner's settings at once: the new theme, not the
   one from up to 60 s ago — Task 2 pytest.
3. The hub is briefly unreachable while a parent is in Settings: the page keeps the parent's theme (no reset to
   Aurora) — Task 2 e2e with `/api/me` answering 503.
4. "Today" on a month cell that is also outside the current month (`opacity-40`) or selected (`bg-hover`): the circle
   stays readable — Task 1 axe in month view.
5. The week view's "now" line visible on Light's white page (accent-2 on page 3:1) — Task 1 (covered by the package's
   contrast pair "accent-2 page text ≥ 4.5", which implies ≥ 3 for the line).

---

### Task 1: Package 1.1.0, theme list, "today" circle, "now" line

**Files:** `frontend/package.json` (+ lock), `backend/app/config.py` (`THEMES`), `frontend/src/locales/{de,en}.ts`
(`themes`), `frontend/src/calendar/MonthGrid.tsx:30`, `frontend/src/calendar/TimeGrid.tsx:60,121`, the planner's
field class(es) (focus ring); tests `tests/test_settings_api.py`, `tests/test_config.py` (new or existing),
`e2e/tests/theme.spec.ts`, `e2e/tests/accessibility.spec.ts`.

- [ ] **Step 1: Failing tests**
  - pytest `test_wall_theme`: PATCH `wall_theme` `light` and `pastel` → 200 and in `/api/config`; `daely` → 422.
  - pytest `test_themes_match_the_package`: `config.THEMES` equals `THEMES` parsed from
    `frontend/node_modules/family-hub-theme/index.js` (the installed package; skip with a reason if not installed).
  - e2e `today is a filled circle`: on the wall (month and week view), the element with `data-testid="today"` has a
    computed `border-radius` ≥ half its width and its `background-color` equals the computed `--fh-accent-2`; its text
    is today's day number.
  - e2e `accessibility.spec.ts`: the wall walk (every view and an event) and the settings walk run once per theme
    (wall theme set by PATCH `/api/settings` as a parent; reset to `aurora` after).
- [ ] **Step 2:** Run → FAIL (422 for `light`, no `today` test id, axe not per theme).
- [ ] **Step 3:** Implement: bump the package; `THEMES = ("aurora", "light", "pastel")`; names; month cell: the number
  in a `span` `data-testid="today"` `inline-grid h-7 min-w-7 place-items-center rounded-full bg-accent-2 px-1 font-bold
  text-page` when today; week header: weekday text, then the number in the same circle when today; "now" line
  `bg-accent-2`; fields' focus ring.
- [ ] **Step 4:** pytest, `npm run lint && npm test && npm run build`, full e2e → PASS. Screenshots of the wall (week,
  month, agenda, an event) and Settings in all three themes, tablet and phone.
- [ ] **Step 5:** Commit `feat: light and pastel themes on the wall and in the settings, today as a circle`.

### Task 2: A parent's theme is current, also while the hub is away

**Files:** `backend/app/auth.py:64` (force refresh when `row.theme != person.theme`), `frontend/src/pages/SettingsPage.tsx`
(no theme reset on `hub_unavailable` — verify; it calls `applyTheme` only on success today); tests
`tests/test_auth.py` (or the file testing the refresh), `e2e/tests/theme.spec.ts`.

- [ ] **Step 1: Failing tests**
  - pytest `test_theme_change_in_the_hub_is_seen_at_once`: fake hub person with theme `aurora`, request `/api/me`
    (theme `aurora`); change the fake hub person's theme to `pastel`; within the 60 s throttle `/api/me` returns
    `pastel`.
  - e2e `the settings keep the theme while the hub is away`: settings loaded in `pastel`; route `/api/me` to 503
    `hub_unavailable`; reload the data (the page's retry) → `data-theme` stays `pastel`. If this passes before the
    change, ledger it as already correct (the planner never had this bug) and keep the test.
- [ ] **Step 2:** Run → pytest FAIL (`aurora` until the throttle passes).
- [ ] **Step 3:** Add `or row.theme != person.theme` to the force condition (same for `language` if the row keeps it).
- [ ] **Step 4:** pytest, e2e theme spec → PASS.
- [ ] **Step 5:** Commit `fix: a parent's new theme shows at once`.

### Task 3: The wall follows a new wall theme without a reload

**Files:** `frontend/src/pages/CalendarPage.tsx:49-55` (re-read `fetchConfig` on the same interval as the calendar
data, `refreshMs`), test `e2e/tests/theme.spec.ts`.

- [ ] **Step 1: Failing test** `the wall follows a new wall theme`: open `/?refresh=1000`, wall theme `aurora`; PATCH
  `wall_theme` `light` as a parent; within 5 s `data-theme` is `light` without navigation; reset to `aurora`.
- [ ] **Step 2:** Run → FAIL (stays `aurora`).
- [ ] **Step 3:** Load the config on mount and every `refreshMs` (one interval, cleared on unmount); apply language
  and wall theme each time.
- [ ] **Step 4:** Full e2e → PASS.
- [ ] **Step 5:** Commit `feat: the wall follows a new wall theme`.
