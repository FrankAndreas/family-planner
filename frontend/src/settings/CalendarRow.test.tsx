import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import '../i18n';
import CalendarRow from './CalendarRow';
import type { Person, SourceCalendar } from './settingsApi';

const lea: Person = { id: 1, name: 'Lea', color: '#16a34a' };
const calendar = (person_id: number | null): SourceCalendar => ({
    id: 5, name: 'Schule', color: '#000000', person_id, visible: true, enabled: true,
} as SourceCalendar);
const row = (person_id: number | null) => render(
    <ul><CalendarRow calendar={calendar(person_id)} people={[lea]} familyColor="#7c3aed" canEnable={false} onChange={() => {}} /></ul>,
);

describe('CalendarRow', () => {
    it('a person\'s calendar shows the person\'s colour, with no colour input to change', () => {
        const { container } = row(1);
        expect(screen.getByText('Farbe von Lea')).toBeInTheDocument();
        expect(screen.getByText('Im Hub festgelegt')).toBeInTheDocument();
        expect(container.querySelector('input[type=color]')).toBeNull();
        expect(screen.queryByRole('button', { name: 'Familienfarbe' })).toBeNull();
    });

    it('a calendar without a person has its colour input and the reset to the family colour', () => {
        const { container } = row(null);
        expect(container.querySelector('input[type=color]')).not.toBeNull();
        expect(screen.getByRole('button', { name: 'Familienfarbe' })).toBeInTheDocument();
    });
});
