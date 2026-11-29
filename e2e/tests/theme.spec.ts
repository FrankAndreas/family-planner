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
