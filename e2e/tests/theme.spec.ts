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
