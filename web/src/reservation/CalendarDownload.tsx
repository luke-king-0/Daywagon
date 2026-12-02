import type { Booking } from '../api';
import { addDays } from '../shared/dates';
import '../shared/checkoutReceipt.css';

const stamp = (iso: string) =>
  new Date(iso)
    .toISOString()
    .replace(/[-:]/g, '')
    .replace(/\.\d{3}/, '');
const compact = (date: string) => date.replace(/-/g, '');
type CalendarBooking = Pick<
  Booking,
  | 'reference'
  | 'deliverySlot'
  | 'collectionSlot'
  | 'pickupDate'
  | 'selfPickup'
  | 'selfReturn'
  | 'dropAddress'
  | 'collectionAddress'
>;
export function CalendarDownload({ booking: b }: { booking: CalendarBooking }) {
  if (!b.reference || !b.deliverySlot) return null;
  const events: string[] = [];
  function event(
    kind: string,
    title: string,
    timing: string[],
    address?: string,
  ) {
    events.push(
      'BEGIN:VEVENT',
      `UID:${b.reference}-${kind}@daywagon.com`,
      `DTSTAMP:${stamp(new Date().toISOString())}`,
      ...timing,
      `SUMMARY:Daywagon ${title}`,
      ...(address ? [`LOCATION:${escapeCalendarText(address)}`] : []),
      'END:VEVENT',
    );
  }
  event(
    'first',
    b.selfPickup ? 'pickup' : 'delivery',
    [
      `DTSTART:${stamp(b.deliverySlot.start)}`,
      `DTEND:${stamp(b.deliverySlot.end)}`,
    ],
    b.dropAddress,
  );
  if (b.collectionSlot)
    event(
      'last',
      b.selfReturn ? 'return' : 'collection',
      [
        `DTSTART:${stamp(b.collectionSlot.start)}`,
        `DTEND:${stamp(b.collectionSlot.end)}`,
      ],
      b.collectionAddress,
    );
  else if (b.selfReturn)
    event(
      'last',
      'return due',
      [
        `DTSTART;VALUE=DATE:${compact(b.pickupDate)}`,
        `DTEND;VALUE=DATE:${compact(addDays(b.pickupDate, 1))}`,
      ],
      b.collectionAddress,
    );
  const file = [
    'BEGIN:VCALENDAR',
    'VERSION:2.0',
    'PRODID:-//Daywagon//Rentals//EN',
    ...events,
    'END:VCALENDAR',
    '',
  ]
    .map(foldCalendarLine)
    .join('\r\n');
  return (
    <div class="booking-calendar">
      <a
        class="rp-btn"
        href={`data:text/calendar;charset=utf-8,${encodeURIComponent(file)}`}
        download={`${b.reference}.ics`}
      >
        Add to calendar
      </a>
      <p>Downloads an .ics file to open in your calendar app.</p>
    </div>
  );
}

function escapeCalendarText(value: string): string {
  return value
    .replace(/\\/g, '\\\\')
    .replace(/\r\n|\r|\n/g, '\\n')
    .replace(/[,;]/g, '\\$&');
}

// iCalendar lines fold at 75 UTF-8 octets without splitting a code point.
function foldCalendarLine(line: string): string {
  let result = '';
  let width = 0;
  const utf8 = new TextEncoder();
  for (const char of line) {
    const bytes = utf8.encode(char).length;
    if (width + bytes > 75) {
      result += '\r\n ';
      width = 1;
    }
    result += char;
    width += bytes;
  }
  return result;
}
