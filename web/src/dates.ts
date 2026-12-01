// Calendar dates travel as plain YYYY-MM-DD strings and are never turned into instants at midnight, so no time zone
// can shift the day. To format one, we take 17:00 UTC of that date (noon or 1 PM in New York, in any season), which
// lands on the same calendar day in America/New_York whatever time zone the browser runs in.
const ZONE = 'America/New_York';

function ymd(s: string): [number, number, number] {
  const [y, m, d] = s.split('-').map(Number);
  return [y, m, d];
}

function noonInstant(date: string): Date {
  const [y, m, d] = ymd(date);
  return new Date(Date.UTC(y, m - 1, d, 17));
}

const dayFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: ZONE,
  weekday: 'short',
  month: 'short',
  day: 'numeric',
});

const longFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: ZONE,
  weekday: 'long',
  month: 'long',
  day: 'numeric',
});

const timeFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: ZONE,
  hour: 'numeric',
  minute: '2-digit',
  hour12: true,
});

const todayFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: ZONE,
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
});

const dateTimeFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: ZONE,
  dateStyle: 'medium',
  timeStyle: 'short',
});

// "Nov 28, 2026, 10:00 AM" in New York time; the input is returned as is when it isn't a date.
export function formatDateTime(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : dateTimeFormat.format(d);
}

// "Sat Dec 5"
export function formatDay(date: string): string {
  const p = Object.fromEntries(
    dayFormat.formatToParts(noonInstant(date)).map((x) => [x.type, x.value]),
  );
  return `${p.weekday} ${p.month} ${p.day}`;
}

// "Saturday, December 5", for accessible names.
export function formatLongDay(date: string): string {
  const p = Object.fromEntries(
    longFormat.formatToParts(noonInstant(date)).map((x) => [x.type, x.value]),
  );
  return `${p.weekday}, ${p.month} ${p.day}`;
}

// The three parts a date chip shows: "Sat", "5", "Dec".
export function chipParts(date: string): {
  weekday: string;
  day: string;
  month: string;
} {
  const [weekday, month, day] = formatDay(date).split(' ');
  return { weekday, day, month };
}

// "Dec 5"
export function formatMonthDay(date: string): string {
  return formatDay(date).replace(/^\S+ /, '');
}

const SPACES = new RegExp('[\\u202f\\u00a0]', 'g');

// "10:42 AM", from an ISO instant. ICU may use a narrow no-break space before AM/PM, so it is normalized.
export function formatClock(iso: string | number): string {
  return timeFormat.format(new Date(iso)).replace(SPACES, ' ');
}

// Today's calendar date in New York.
export function todayInNewYork(now: Date = new Date()): string {
  const p = Object.fromEntries(
    todayFormat.formatToParts(now).map((x) => [x.type, x.value]),
  );
  return `${p.year}-${p.month}-${p.day}`;
}

export function addDays(date: string, n: number): string {
  const [y, m, d] = ymd(date);
  return new Date(Date.UTC(y, m - 1, d + n)).toISOString().slice(0, 10);
}

// The Monday on or before the date, which groups Saturday and Sunday into one week.
export function weekStart(date: string): string {
  const [y, m, d] = ymd(date);
  const dow = (new Date(Date.UTC(y, m - 1, d)).getUTCDay() + 6) % 7;
  return addDays(date, -dow);
}

// "29:05"
export function formatCountdown(ms: number): string {
  const total = Math.max(0, Math.ceil(ms / 1000));
  const mm = String(Math.floor(total / 60)).padStart(2, '0');
  const ss = String(total % 60).padStart(2, '0');
  return `${mm}:${ss}`;
}

// "Sat 8–11 AM" from the API becomes "8–11 AM", for places that show the day beside it.
export const shortLabel = (label: string) =>
  label.replace(/^[A-Za-z]{3}\s+/, '');

const deadlineFormat = new Intl.DateTimeFormat('en-US', {
  timeZone: ZONE,
  weekday: 'short',
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
  hour12: true,
});

// "Wed Dec 16, 9 AM" in New York time, from an ISO instant ("" when it isn't one). Minutes show only when not :00.
export function formatDeadline(iso?: string): string {
  const d = iso ? new Date(iso) : undefined;
  if (!d || Number.isNaN(d.getTime())) return '';
  const p = Object.fromEntries(
    deadlineFormat.formatToParts(d).map((x) => [x.type, x.value]),
  );
  const time = p.minute === '00' ? p.hour : `${p.hour}:${p.minute}`;
  return `${p.weekday} ${p.month} ${p.day}, ${time} ${p.dayPeriod}`;
}
