import { expect, test } from '@playwright/test';
import { adminToken, API, asHubAdmin, ensureSource, FEED, loginAsAdmin } from './helpers';

test('a parent adds a Google calendar and gives it to a person', async ({ page, request }) => {
    const errors = await loginAsAdmin(page, request);
    await page.goto('/settings');
    // The other tests may have added the feed already; this one adds it under its own name
    await page.getByRole('button', { name: 'Add source' }).click();
    await page.getByLabel('Name').fill('Mama');
    await page.getByLabel('Secret address in iCal format').fill(FEED);
    await page.getByRole('button', { name: 'Add', exact: true }).click();
    const card = page.locator('section.glass-card', { has: page.getByRole('heading', { name: /^Mama/ }) });
    await expect(card).toBeVisible();
    await card.getByLabel('Belongs to').selectOption({ label: 'Admin' });
    await expect.poll(async () => {
        const calendars = await (await request.get(`${API}/calendars`)).json();
        return calendars.find((c: { name: string }) => c.name === 'Mama')?.person?.name;
    }).toBe('Admin');
    expect(errors).toEqual([]);
});

test('a wrong address is refused and nothing is saved', async ({ page, request }) => {
    await loginAsAdmin(page, request);
    await page.goto('/settings');
    await page.getByRole('button', { name: 'Add source' }).click();
    await page.getByLabel('Name').fill('Kaputt');
    await page.getByLabel('Secret address in iCal format').fill('http://127.0.0.1:8140/nope.ics');
    await page.getByRole('button', { name: 'Add', exact: true }).click();
    await expect(page.getByRole('alert')).toHaveText('Address invalid or reset');
});

test('without a login the settings go to the hub', async ({ page }) => {
    await page.goto('/settings');
    await expect(page).toHaveURL(/localhost:8130\/\?next=/);
});

test('a calendar given to a person shows the person\'s colour in settings and on the wall', async ({ page, request }) => {
    await ensureSource(request);
    // A colour of its own: with the hub's default the test would pass on the stripes' fallback colour alone
    const COLOR = '#e11d48';
    const hubAdmin = (await asHubAdmin<{ id: number; name: string; color: string | null }[]>(request, 'GET', '/api/people'))
        .find(p => p.name === 'Admin')!;
    await asHubAdmin(request, 'PATCH', `/api/people/${hubAdmin.id}`, { color: COLOR });
    const rgb = (hex: string) => `rgb(${[1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16)).join(', ')})`;
    try {
        // Logging in after the change: the new login carries the colour, so the planner refreshes its people at once
        const errors = await loginAsAdmin(page, request);
        const headers = { Authorization: `Bearer ${await adminToken(request)}` };
        // The calendar has a colour of its own, which the person's must beat
        const own = (await (await request.get(`${API}/calendars`, { headers })).json()).find((c: { name: string }) => c.name === 'Familie');
        const patch = (data: object) => request.patch(`${API}/calendars/${own.id}`, { headers, data });
        expect((await patch({ color: '#000000' })).ok()).toBe(true);
        await page.goto('/settings');
        const card = page.locator('section.glass-card', { has: page.getByRole('heading', { name: /^Familie/ }) });
        await card.getByLabel('Belongs to').first().selectOption({ label: 'Admin' });
        try {
            await expect(card.getByText("Admin's colour").first()).toBeVisible();
            await expect(card.locator('input[type=color]')).toHaveCount(0);
            const calendars = await (await request.get(`${API}/calendars`, { headers })).json();
            const familie = calendars.find((c: { name: string }) => c.name === 'Familie');
            expect(familie.person.name).toBe('Admin');
            expect(familie.color).toBe(COLOR);
            await page.goto('/display');
            await expect(page.getByText('Zahnarzt')).toBeVisible();
            const stripes = await page.getByTestId('stripe').all();
            expect(stripes.length).toBeGreaterThan(0);
            for (const stripe of stripes) await expect(stripe).toHaveCSS('background-color', rgb(COLOR));
        } finally {
            await page.goto('/settings');
            await card.getByLabel('Belongs to').first().selectOption({ label: 'Family' });
            await expect(card.locator('input[type=color]').first()).toBeVisible();
            await patch({ color: null });
        }
        expect(errors).toEqual([]);
    } finally {
        await asHubAdmin(request, 'PATCH', `/api/people/${hubAdmin.id}`, { color: hubAdmin.color });
    }
});
