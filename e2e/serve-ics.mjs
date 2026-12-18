// A calendar feed for the browser tests, served on port 8140 like a Google secret address.
//
// Its events are around today, so the wall's week view shows them whenever the tests run. Invented events only.
// Usage: node serve-ics.mjs <folder>  (the feed is written to <folder>/family.ics, which is all that is served)

import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';

const folder = path.resolve(process.argv[2]);
fs.mkdirSync(folder, { recursive: true });

const day = (d) => `${d.getFullYear()}${String(d.getMonth() + 1).padStart(2, '0')}${String(d.getDate()).padStart(2, '0')}`;
const today = new Date();
const tomorrow = new Date(today.getFullYear(), today.getMonth(), today.getDate() + 1);
const afterTomorrow = new Date(today.getFullYear(), today.getMonth(), today.getDate() + 2);
const events = [
    ['zahnarzt@e2e', `DTSTART;TZID=Europe/Zurich:${day(today)}T100000`, `DTEND;TZID=Europe/Zurich:${day(today)}T110000`, 'Zahnarzt'],
    ['pizza@e2e', `DTSTART;TZID=Europe/Zurich:${day(tomorrow)}T180000`, `DTEND;TZID=Europe/Zurich:${day(tomorrow)}T200000`, 'Pizza bei Omi'],
    ['ferien@e2e', `DTSTART;VALUE=DATE:${day(today)}`, `DTEND;VALUE=DATE:${day(afterTomorrow)}`, 'Herbstlager'],
];
const lines = ['BEGIN:VCALENDAR', 'VERSION:2.0', 'PRODID:-//e2e//planner//DE'];
for (const [uid, start, end, summary] of events) {
    lines.push('BEGIN:VEVENT', `UID:${uid}`, 'DTSTAMP:20261101T000000Z', start, end, `SUMMARY:${summary}`, 'END:VEVENT');
}
lines.push('END:VCALENDAR');
fs.writeFileSync(path.join(folder, 'family.ics'), lines.join('\r\n') + '\r\n');

http.createServer((request, response) => {
    // Only the feed itself, whatever the path says
    const found = request.method === 'GET' || request.method === 'HEAD';
    if (!found || new URL(request.url, 'http://localhost').pathname !== '/family.ics') {
        response.writeHead(found ? 404 : 405).end();
        return;
    }
    const body = fs.readFileSync(path.join(folder, 'family.ics'));
    response.writeHead(200, { 'Content-Type': 'text/calendar', 'Content-Length': body.length });
    response.end(request.method === 'HEAD' ? undefined : body);
}).listen(8140, '127.0.0.1');
