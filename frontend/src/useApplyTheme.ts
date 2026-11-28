import { applyTheme } from 'family-hub-theme';
import { useCallback, useEffect, useRef } from 'react';

// Applies a page's theme (family-hub-theme) only while the page is shown: the wall's comes with /api/config, the
// parent's with /api/me, and an answer that arrives after the page was left must not paint the next page
export function useApplyTheme(): (theme: string | null | undefined) => void {
    const shown = useRef(true);
    useEffect(() => {
        shown.current = true;
        return () => { shown.current = false; };
    }, []);
    return useCallback((theme) => {
        if (shown.current) applyTheme(theme);
    }, []);
}
