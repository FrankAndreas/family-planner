import { renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { useApplyTheme } from './useApplyTheme';

// A page's theme comes with a request (the wall's config, the parent's /me). An answer that arrives after the page was
// left must not paint the next page: a parent's theme on the wall, or the wall's in the settings (review 2026-11-28)
describe('useApplyTheme', () => {
    beforeEach(() => {
        delete document.documentElement.dataset.theme;
        localStorage.clear();
    });

    it('applies the theme while the page is shown', () => {
        const { result } = renderHook(() => useApplyTheme());
        result.current('aurora');
        expect(document.documentElement.dataset.theme).toBe('aurora');
        expect(localStorage.getItem('family-theme')).toBe('aurora');
    });

    it('ignores an answer that arrives after the page was left', () => {
        const { result, unmount } = renderHook(() => useApplyTheme());
        const apply = result.current;
        unmount();
        apply('aurora');
        expect(document.documentElement.dataset.theme).toBeUndefined();
        expect(localStorage.getItem('family-theme')).toBeNull();
    });
});
