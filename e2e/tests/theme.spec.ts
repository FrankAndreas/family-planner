import { expect, test } from '@playwright/test';
import { API, FRONTEND, adminToken, ensureSource, loginAsAdmin } from './helpers';

// Themes (family-hub design 2026-11-28): the wall shows the family's wall theme (no login there), the settings the
// logged-in parent's theme
test('the page loads theme-init.js', async ({ request }) => {
    const response = await request.get(`${FRONTEND}/theme-init.js`);
    expect(response.status()).toBe(200);
    expect(response.headers()['content-type']).toContain('javascript');
    expect(await response.text()).toContain('family-theme');
});

test('the wall applies the wall theme a parent picked', async ({ page, request }) => {
    await ensureSource(request);
    const token = await adminToken(request);
    const saved = await request.patch(`${API}/settings`, { data: { wall_theme: 'aurora' }, headers: { Authorization: `Bearer ${token}` } });
    expect(saved.ok()).toBe(true);
    await page.goto('/theme-init.js');
    await page.evaluate(() => localStorage.removeItem('family-theme'));
    await page.goto('/display');
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'aurora');
    // Applied from the planner's config (written to storage), not only from the last page load
    await expect.poll(() => page.evaluate(() => localStorage.getItem('family-theme'))).toBe('aurora');
});

test('the settings apply the parent theme', async ({ page, request }) => {
    await page.goto('/theme-init.js');
    await page.evaluate(() => localStorage.removeItem('family-theme'));
    const errors = await loginAsAdmin(page, request);
    await page.goto('/settings');
    await expect.poll(() => page.evaluate(() => localStorage.getItem('family-theme'))).toBe('aurora');
    await expect.poll(() => page.locator('.glass-card').first().evaluate(e => getComputedStyle(e).backdropFilter)).toContain('blur');
    expect(errors).toEqual([]);
});

// "Today" is a filled orange circle with the day number, as on a wall calendar (light themes design 2026-11-29)
test('today is a filled circle', async ({ page, request }) => {
    await ensureSource(request);
    for (const view of ['week', 'month']) {
        await page.goto(`/display?view=${view}`);
        const today = page.getByTestId('today');
        await expect(today).toHaveText(String(new Date().getDate()));
        const look = await today.evaluate(e => {
            const style = getComputedStyle(e);
            const probe = document.createElement('div');
            probe.style.backgroundColor = 'var(--fh-accent-2)';
            document.body.append(probe);
            const accent = getComputedStyle(probe).backgroundColor;
            probe.remove();
            return { radius: parseFloat(style.borderTopLeftRadius), width: e.getBoundingClientRect().width, background: style.backgroundColor, accent };
        });
        expect(look.radius, view).toBeGreaterThanOrEqual(look.width / 2 - 0.5);
        expect(look.background, view).toBe(look.accent);
    }
});

// A short hub outage must not reset a parent's look to the default (only a logout or no access does)
test('the settings keep the theme while the hub is away', async ({ page, request }) => {
    let down = false;
    await page.route('**/api/me', async route => {
        if (down) return route.fulfill({ status: 503, json: { detail: 'hub_unavailable' } });
        const response = await route.fetch();
        await route.fulfill({ response, json: { ...(await response.json()), theme: 'pastel' } });
    });
    await loginAsAdmin(page, request);
    await page.goto('/settings');
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'pastel');
    down = true;
    await page.reload();
    // Without the parent's answer the page speaks the default language
    await expect(page.getByText(/can't be reached right now|gerade nicht erreichbar/)).toBeVisible();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'pastel');
});

// The kitchen tablet is never reloaded by hand: a new wall theme arrives with the wall's next refresh
test('the wall follows a new wall theme', async ({ page, request }) => {
    await ensureSource(request);
    const token = await adminToken(request);
    const pick = (wall_theme: string) => request.patch(`${API}/settings`, { data: { wall_theme }, headers: { Authorization: `Bearer ${token}` } });
    expect((await pick('aurora')).ok()).toBe(true);
    try {
        await page.goto('/display?refresh=1000');
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'aurora');
        expect((await pick('light')).ok()).toBe(true);
        await expect(page.locator('html')).toHaveAttribute('data-theme', 'light', { timeout: 5000 });
    } finally {
        await pick('aurora');
    }
});

// Another month's days are told apart by more than a slightly greyer number (light themes minors)
test('other-month days have their own background', async ({ page, request }) => {
    await ensureSource(request);
    await page.goto('/display?view=month');
    const cells = page.getByTestId('month-day');
    await expect(cells).toHaveCount(42);
    const backgrounds = await cells.evaluateAll(all => all.map(e => getComputedStyle(e).backgroundColor));
    // The grid starts on a Monday: its first cell is in another month unless the month starts on a Monday
    const firstOfMonth = new Date(); firstOfMonth.setDate(1);
    const outside = (firstOfMonth.getDay() + 6) % 7;
    test.skip(outside === 0, 'this month starts on a Monday');
    expect(backgrounds[0]).not.toBe(backgrounds[outside + 7]);
});
