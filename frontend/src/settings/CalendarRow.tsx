import { useTranslation } from 'react-i18next';
import { DEFAULT_PERSON_COLOR } from '../calendar/colors';
import ColorInput from './ColorInput';
import type { Person, SourceCalendar } from './settingsApi';

type Props = {
    calendar: SourceCalendar;
    people: Person[];
    familyColor: string;
    canEnable: boolean;
    onChange: (change: Partial<Pick<SourceCalendar, 'person_id' | 'color' | 'visible' | 'enabled'>>) => void;
};

// One calendar: shown at all (iCloud), whose it is, its colour, shown or hidden
export default function CalendarRow({ calendar, people, familyColor, canEnable, onChange }: Props) {
    const { t } = useTranslation();
    const person = people.find((p) => p.id === calendar.person_id);
    // A person's colour comes from the hub and wins over the calendar's own
    const color = person ? person.color ?? DEFAULT_PERSON_COLOR : calendar.color ?? familyColor;
    return (
        <li className="flex flex-wrap items-center gap-3 border-t border-line py-2">
            {canEnable && (
                <label className="flex min-h-12 items-center gap-2">
                    <input type="checkbox" className="h-5 w-5" checked={calendar.enabled}
                           onChange={(e) => onChange({ enabled: e.target.checked })} />
                    <span className="sr-only">{t('settings.enabled')}</span>
                </label>
            )}
            <span className="min-w-32 flex-1 text-base">{calendar.name}</span>
            <label className="text-sm text-muted">
                {t('settings.whose')}
                <select className="ml-2 min-h-12 rounded-lg border border-line-strong bg-field px-2 text-base text-ink"
                        value={calendar.person_id ?? ''} disabled={!calendar.enabled}
                        onChange={(e) => onChange({ person_id: e.target.value ? Number(e.target.value) : null })}>
                    <option value="">{t('settings.family')}</option>
                    {people.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
                </select>
            </label>
            {person ? (
                <span className="flex items-center gap-2 text-sm text-muted">
                    <span aria-hidden="true" className="h-6 w-6 rounded-full border border-line-strong" style={{ backgroundColor: color }} />
                    <span>
                        {t('settings.personColor', { name: person.name })}
                        <span className="block text-xs">{t('settings.personColorHint')}</span>
                    </span>
                </span>
            ) : (
                <>
                    <label className="flex items-center gap-2 text-sm text-muted">
                        {t('settings.color')}
                        <ColorInput value={color} disabled={!calendar.enabled} label={t('settings.color')}
                                    onCommit={(next) => onChange({ color: next })} />
                    </label>
                    {calendar.color && (
                        <button type="button" className="min-h-12 rounded-lg bg-hover px-3 text-sm" onClick={() => onChange({ color: null })}>
                            {t('settings.colorReset')}
                        </button>
                    )}
                </>
            )}
            <label className="flex min-h-12 items-center gap-2 text-base">
                <input type="checkbox" className="h-5 w-5" checked={calendar.visible} disabled={!calendar.enabled}
                       onChange={(e) => onChange({ visible: e.target.checked })} />
                {t('settings.visible')}
            </label>
        </li>
    );
}
