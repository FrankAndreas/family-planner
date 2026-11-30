# Person colours, step 2: family-planner – Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A calendar that belongs to a person always shows the person's colour; only calendars without a person have
their own colour.

**Architecture:** One rule in `public_api.calendar_color`, mirrored in the settings row. The stored `calendars.color`
of a person's calendar is kept (unused) so a calendar given back to "Familie" gets its old colour again. A person's own
colour change is seen at once by extending the existing "login differs from the stored row" refresh to the colour.
The event look stays (per-calendar stripes in the time grid, dots in agenda and month).

**Tech Stack:** React 19 + Vite + Tailwind v4, FastAPI, pytest, vitest, Playwright + axe.

**Spec:** `family-hub/docs/superpowers/specs/2026-11-29-person-colours-design.md`.

## Global Constraints

- Effective colour: `person (active) ? person.color ?? '#64748b' : calendar.color ?? family_color`.
- A person no longer listed by the hub (`is_active` false) counts as no person (existing rule).
- No migration; no change to `EventBlock`/`Stripes`, agenda or month dots.
- Conventional PR title; the user merges. Public repo: invented names.

## Review Focus

1. A person's calendar with an old own colour: shows the person's colour; given back to "Familie" it shows its old
   colour again — Task 1 pytest.
2. A person without a colour: their calendars are `#64748b`, not the family colour — Task 1 pytest.
3. A person changes their colour in the hub and opens the planner: the new colour without the 60 s wait — Task 2
   pytest (as `test_theme_change_in_the_hub_is_seen_at_once`).
4. During a hub outage a colour that differs from the stored row keeps the person in — Task 2 pytest.
5. Settings for a person's calendar: no colour input and no "Farbe der Person" button, a swatch with the person's
   name instead — Task 1 vitest/e2e.

---

### Task 1: The person's colour wins

**Files:** `backend/app/public_api.py:27-30` (`calendar_color`), `frontend/src/settings/CalendarRow.tsx` (person:
swatch `aria-hidden` + text `settings.personColor` "Farbe von {{name}}" / "{{name}}'s colour", hint
`settings.personColorHint` "Im Hub festgelegt" / "Set in the hub"; no person: `ColorInput` and reset as today), the
reset button's text `settings.colorReset` becomes "Familienfarbe" / "Family colour" (it now resets to the family
colour), `frontend/src/locales/de.ts`, `en.ts`; tests `tests/test_events_api.py`, `frontend/src/settings/CalendarRow.test.tsx`
(new), `e2e/tests/settings.spec.ts`.

- [ ] **Step 1: Failing tests**
  - pytest: rewrite `test_calendar_color_precedence` → `{own.id: "#16a34a", persons.id: "#16a34a", family.id:
    "#7c3aed"}` (Lea's calendar with its own `#000000` shows Lea's colour); new
    `test_a_calendar_given_back_to_the_family_gets_its_own_colour_again` (`person=None`, `color="#000000"` →
    `#000000`); new `test_a_person_without_a_colour_shows_the_default` (`color=None` → `#64748b`).
  - vitest `CalendarRow`: with a person → text "Farbe von Lea", no `input[type=color]`; without → the colour input.
  - e2e: a parent gives a calendar to a person → the row shows "Farbe von <Name>" and the wall's event stripe has the
    person's colour.
- [ ] **Step 2:** Run → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** pytest, `npm run lint && npm test && npm run build`, full e2e → PASS; screenshots of settings and
  the week view in the three themes.
- [ ] **Step 5:** Commit `feat: a person's calendars always show the person's colour`.

### Task 2: A new colour is seen at once

**Files:** `backend/app/auth.py:~70` (the mismatch is `(row.theme, row.color) != (person.theme, person.color)`;
`_forced_for` remembers `(theme, color)`), tests `tests/test_hub_login.py`.

- [ ] **Step 1: Failing tests** `test_colour_change_in_the_hub_is_seen_at_once` (replace the fake hub person's colour
  without `on_change`, `hub.client.forget()` → `/api/me`'s person and `/api/calendars` show the new colour) and
  `test_a_colour_that_differs_during_an_outage_keeps_the_person_in` (row colour changed in the DB, hub down → 200);
  the existing "refreshed once" test also with a colour difference.
- [ ] **Step 2:** Run → FAIL (first one).
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** pytest → PASS.
- [ ] **Step 5:** Commit `fix: a person's new colour is seen at once`.
