import type { Booking } from './api';
import { addDays } from './dates';

const stamp = (iso: string) =>
  new Date(iso)
    .toISOString()
    .replace(/[-:]/g, '')
    .replace(/\.\d{3}/, '');
const compact = (date: string) => date.replace(/-/g, '');
export function CalendarDownload({ booking: b }: { booking: Booking }) {
  if (!b.reference || !b.deliverySlot) return null;
  const events: string[] = [];
  function event(kind: string, title: string, timing: string[]) {
    events.push(
      'BEGIN:VEVENT',
      `UID:${b.reference}-${kind}@daywagon.com`,
      `DTSTAMP:${stamp(new Date().toISOString())}`,
      ...timing,
      `SUMMARY:Daywagon ${title}`,
      'END:VEVENT',
    );
  }
  event('first', b.selfPickup ? 'pickup' : 'delivery', [
    `DTSTART:${stamp(b.deliverySlot.start)}`,
    `DTEND:${stamp(b.deliverySlot.end)}`,
  ]);
  if (b.collectionSlot)
    event('last', b.selfReturn ? 'return' : 'collection', [
      `DTSTART:${stamp(b.collectionSlot.start)}`,
      `DTEND:${stamp(b.collectionSlot.end)}`,
    ]);
  else if (b.selfReturn)
    event('last', 'return due', [
      `DTSTART;VALUE=DATE:${compact(b.pickupDate)}`,
      `DTEND;VALUE=DATE:${compact(addDays(b.pickupDate, 1))}`,
    ]);
  const file = [
    'BEGIN:VCALENDAR',
    'VERSION:2.0',
    'PRODID:-//Daywagon//Rentals//EN',
    ...events,
    'END:VCALENDAR',
    '',
  ].join('\r\n');
  return (
    <a
      class="rp-link"
      href={`data:text/calendar;charset=utf-8,${encodeURIComponent(file)}`}
      download={`${b.reference}.ics`}
    >
      Add to calendar
    </a>
  );
}
