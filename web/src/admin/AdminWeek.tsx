import { useState } from 'preact/hooks';
import { adminApi, type Stop } from './adminApi';
import { Title, LoadState, useAdminData } from './AdminParts';
import { KIND_LABEL } from './AdminViews';
import {
  addDays,
  chipParts,
  formatLongDay,
  todayInNewYork,
  weekStart,
} from '../shared/dates';

function hourLabel(hour: number) {
  return hour === 12 ? 'Noon' : `${hour % 12 || 12} ${hour < 12 ? 'am' : 'pm'}`;
}

function stopEnd(stop: Stop) {
  const start = stop.startMinute ?? 1440;
  return stop.endMinute && stop.endMinute > start ? stop.endMinute : start + 60;
}

function EventLink({ stop }: { stop: Stop }) {
  return (
    <a
      class="week-event"
      data-kind={stop.kind}
      href={`#/admin/booking/${stop.bookingId}`}
    >
      <strong>{stop.customerName}</strong>
      <span>{KIND_LABEL[stop.kind] ?? stop.kind}</span>
      <span>{stop.windowLabel}</span>
    </a>
  );
}

export function AdminWeek({ onExpired }: { onExpired: () => void }) {
  const today = todayInNewYork();
  const current = addDays(weekStart(addDays(today, 1)), -1);
  const [start, setStart] = useState(current);
  const end = addDays(start, 6);
  const state = useAdminData(
    async () => {
      const [days, blocked] = await Promise.all([
        Promise.all(
          Array.from({ length: 7 }, (_, i) => adminApi.day(addDays(start, i))),
        ),
        adminApi.blocks(start, end),
      ]);
      const timed = days
        .flatMap((d) => d.stops)
        .filter((s) => (s.startMinute ?? 1440) < 1440);
      const first = Math.floor(
        Math.min(420, ...timed.map((s) => s.startMinute!)) / 60,
      );
      const last = Math.ceil(
        Math.min(1440, Math.max(1260, ...timed.map(stopEnd))) / 60,
      );
      return {
        days,
        blocks: blocked.blocks,
        first,
        hours: Array.from({ length: last - first }, (_, i) => first + i),
      };
    },
    [start],
    onExpired,
  );
  const data = state.data;
  const month = new Intl.DateTimeFormat('en-US', {
    month: 'long',
    year: 'numeric',
    timeZone: 'UTC',
  });
  const monthTitle = month.format(new Date(addDays(start, 3) + 'T12:00:00Z'));
  return (
    <div class="step-panel admin-week">
      <a class="step-back" href="#/admin">
        ← All days
      </a>
      <Title>Week calendar</Title>
      <div class="week-toolbar">
        <h2 aria-live="polite">{monthTitle}</h2>
        <div class="week-nav">
          <button
            class="admin-btn"
            aria-label="Previous week"
            onClick={() => setStart(addDays(start, -7))}
          >
            ‹
          </button>
          <button
            class="admin-btn"
            disabled={start === current}
            onClick={() => setStart(current)}
          >
            This week
          </button>
          <button
            class="admin-btn"
            aria-label="Next week"
            onClick={() => setStart(addDays(start, 7))}
          >
            ›
          </button>
        </div>
      </div>
      <LoadState state={state}>
        {data && (
          <div
            class="week-scroll"
            role="region"
            aria-label="Weekly schedule in Eastern time"
            tabIndex={0}
          >
            <div class="week-sheet" style={{ '--hours': data.hours.length }}>
              <div class="week-head">
                <span class="week-zone">ET</span>
                {data.days.map((day) => {
                  const p = chipParts(day.date);
                  return (
                    <a
                      key={day.date}
                      href={`#/admin/day/${day.date}`}
                      aria-label={formatLongDay(day.date)}
                      aria-current={day.date === today ? 'date' : undefined}
                    >
                      <span>{p.weekday}</span> <b>{p.day}</b>
                    </a>
                  );
                })}
              </div>
              <div class="week-band">
                <span>All-day / blocks</span>
                {data.days.map((day) => (
                  <div key={day.date}>
                    {data.blocks
                      .filter((b) => b.date === day.date)
                      .map((b) => (
                        <div class="week-block" key={b.windowId || 'all'}>
                          Blocked · {b.windowLabel || b.windowId || 'All day'}
                        </div>
                      ))}
                    {day.stops
                      .filter((s) => (s.startMinute ?? 1440) >= 1440)
                      .map((s) => (
                        <EventLink key={s.bookingId + s.kind} stop={s} />
                      ))}
                  </div>
                ))}
              </div>
              <div class="week-body">
                <div class="week-ruler">
                  {data.hours.map((h) => (
                    <span key={h}>{hourLabel(h)}</span>
                  ))}
                </div>
                {data.days.map((day) => (
                  <div
                    class="week-column"
                    key={day.date}
                    aria-label={formatLongDay(day.date)}
                  >
                    {day.stops
                      .filter((s) => (s.startMinute ?? 1440) < 1440)
                      .map((stop) => {
                        const offset =
                          (stop.startMinute! - data.first * 60) / 5;
                        const endOffset =
                          (Math.min(1440, stopEnd(stop)) - data.first * 60) / 5;
                        return (
                          <div
                            key={stop.bookingId + stop.kind}
                            class="week-slot"
                            style={{
                              gridRow: `${Math.floor(offset) + 1} / ${Math.ceil(endOffset) + 1}`,
                            }}
                          >
                            <EventLink stop={stop} />
                          </div>
                        );
                      })}
                  </div>
                ))}
              </div>
            </div>
          </div>
        )}
      </LoadState>
    </div>
  );
}
