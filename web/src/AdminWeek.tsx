import { useState } from 'preact/hooks';
import { adminApi } from './adminApi';
import { Title, LoadState, useAdminData } from './AdminParts';
import { KIND_LABEL } from './AdminViews';
import { addDays, formatDay, todayInNewYork, weekStart } from './dates';

function timeLabel(minute: number) {
  if (minute >= 1440) return 'Other times';
  const hour = Math.floor(minute / 60);
  return `${hour % 12 || 12}:${String(minute % 60).padStart(2, '0')} ${hour >= 12 ? 'pm' : 'am'}`;
}

export function AdminWeek({ onExpired }: { onExpired: () => void }) {
  const today = todayInNewYork();
  const current = weekStart(today);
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
      const times = [
        ...new Set(
          days.flatMap((day) =>
            day.stops.map((stop) => stop.startMinute ?? 1440),
          ),
        ),
      ].sort((a, b) => a - b);
      return { days, times, blocks: blocked.blocks };
    },
    [start],
    onExpired,
  );
  const data = state.data;
  return (
    <div class="step-panel admin-week">
      <a class="step-back" href="#/admin">
        ← All days
      </a>
      <Title>Week calendar</Title>
      <div class="week-toolbar">
        <button class="admin-btn" onClick={() => setStart(addDays(start, -7))}>
          Previous week
        </button>
        <button
          class="admin-btn"
          disabled={start === current}
          onClick={() => setStart(current)}
        >
          This week
        </button>
        <button class="admin-btn" onClick={() => setStart(addDays(start, 7))}>
          Next week
        </button>
      </div>
      <h2 class="admin-window" aria-live="polite">
        {formatDay(start)} – {formatDay(end)}, {end.slice(0, 4)}
      </h2>
      <LoadState state={state}>
        {data && (
          <>
            <div
              class="week-scroll"
              role="region"
              aria-label="Weekly schedule"
              tabIndex={0}
            >
              <table class="week-table">
                <thead>
                  <tr>
                    <th scope="col">Eastern time</th>
                    {data.days.map((day) => (
                      <th key={day.date} scope="col">
                        <a
                          href={`#/admin/day/${day.date}`}
                          aria-current={day.date === today ? 'date' : undefined}
                        >
                          {formatDay(day.date)}
                        </a>
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {data.blocks.length > 0 && (
                    <tr>
                      <th scope="row">Blocked</th>
                      {data.days.map((day) => (
                        <td key={day.date}>
                          {data.blocks
                            .filter((b) => b.date === day.date)
                            .map((b) => (
                              <div key={b.windowId || 'all'}>
                                {b.windowLabel || b.windowId || 'All day'}
                              </div>
                            ))}
                        </td>
                      ))}
                    </tr>
                  )}
                  {data.times.map((time) => (
                    <tr key={time}>
                      <th scope="row">{timeLabel(time)}</th>
                      {data.days.map((day) => (
                        <td key={day.date}>
                          {day.stops
                            .filter((s) => (s.startMinute ?? 1440) === time)
                            .map((s) => (
                              <a
                                class="week-event"
                                data-kind={s.kind}
                                key={s.bookingId + s.kind}
                                href={`#/admin/booking/${s.bookingId}`}
                              >
                                <strong>{KIND_LABEL[s.kind] ?? s.kind}</strong>
                                <span>{s.windowLabel}</span>
                                <span>{s.customerName}</span>
                              </a>
                            ))}
                        </td>
                      ))}
                    </tr>
                  ))}
                  {data.times.length === 0 && (
                    <tr>
                      <td colSpan={8}>No stops scheduled this week.</td>
                    </tr>
                  )}
                </tbody>
              </table>
            </div>
          </>
        )}
      </LoadState>
    </div>
  );
}
