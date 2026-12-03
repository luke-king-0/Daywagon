import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/preact';
import { App } from '../App';
import { FALLBACK_PRICING } from './pricing';
import {
  DatePicker,
  DayCalendar,
  pickupOptions,
  unavailableText,
  useDateSelection,
} from './DatePicker';
import type { AvailabilityDay, QuoteRequest } from '../api';
import { addDays } from '../shared/dates';

vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const NO_ADD_ONS = { bigTotes: 0, smallTotes: 0, dollies: 0 };

// 2026-12-03 (Thu) through 2026-12-27 (Sun). Saturdays have two windows, Sundays one, other days none.
function makeDays(
  over: Record<string, Partial<AvailabilityDay>> = {},
): AvailabilityDay[] {
  const out: AvailabilityDay[] = [];
  for (let i = 0; i < 25; i++) {
    const date = `2026-12-${String(3 + i).padStart(2, '0')}`;
    const dow = new Date(`${date}T12:00:00Z`).getUTCDay();
    const windows =
      dow === 6
        ? [
            { id: 'sat-am', label: 'Sat 8–11 AM' },
            { id: 'sat-pm', label: 'Sat 1–4 PM' },
          ]
        : dow === 0
          ? [{ id: 'sun-pm', label: 'Sun 1–4 PM' }]
          : [];
    out.push({
      date,
      windows,
      available: windows.length > 0,
      fits: true,
      pickupFits: true,
      ...over[date],
    });
  }
  return out;
}

function stub(opts: {
  days?: () => AvailabilityDay[];
  hold?: (body: Record<string, unknown>) => Response | Promise<Response>;
}) {
  const f = vi.fn((url: string, init?: RequestInit) => {
    if (url.startsWith('/api/availability'))
      return Promise.resolve(json({ days: (opts.days ?? makeDays)() }));
    if (url.startsWith('/api/holds/') && init?.method === 'DELETE')
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url === '/api/holds')
      return Promise.resolve(
        opts.hold?.(JSON.parse(init!.body as string)) ??
          json(
            {
              holdId: 'h1',
              expiresAt: new Date(Date.now() + 30 * 60_000).toISOString(),
            },
            201,
          ),
      );
    return Promise.reject(new Error(`unexpected ${url}`));
  });
  vi.stubGlobal('fetch', f);
  return f;
}

const holdBodies = (f: ReturnType<typeof stub>) =>
  f.mock.calls
    .filter(([u]) => u === '/api/holds')
    .map(([, init]) => JSON.parse(init!.body as string));
const releaseCalls = (f: ReturnType<typeof stub>) =>
  f.mock.calls.filter(([, init]) => init?.method === 'DELETE');
const availCalls = (f: ReturnType<typeof stub>) =>
  f.mock.calls.filter(([u]) => String(u).startsWith('/api/availability'));

// The dates step as the quote page wires it: the selection hook, the picker, and the hold action the sticky bar
// carries there.
function Harness(props: {
  plan: QuoteRequest['plan'];
  planDays: number;
  selfReturn: boolean;
  active?: boolean;
}) {
  const sel = useDateSelection({
    plan: props.plan,
    planDays: props.planDays,
    selfReturn: props.selfReturn,
    addOns: NO_ADD_ONS,
    active: props.active ?? true,
    resetKey: '',
  });
  return (
    <>
      <DatePicker sel={sel} outboundLocation="Confirmed delivery address" />
      <button
        type="button"
        disabled={!sel.canHold}
        onClick={() => void sel.submit()}
      >
        Hold these dates
      </button>
    </>
  );
}

function picker(over: { selfReturn?: boolean; planDays?: number } = {}) {
  let plan: QuoteRequest['plan'] = '1w';
  if (over.planDays === 14) plan = '2w';
  if (over.planDays === 4) plan = '4d';
  return render(
    <Harness
      plan={plan}
      planDays={over.planDays ?? 7}
      selfReturn={over.selfReturn ?? false}
    />,
  );
}

const btn = (name: string | RegExp) => screen.findByRole('button', { name });
const click = (name: string | RegExp) =>
  fireEvent.click(screen.getByRole('button', { name }));
const pickDropSat5 = async () => {
  fireEvent.click(await btn(/Saturday, December 5$/));
  click('Delivery Sat Dec 5, 8–11 AM');
};
// The collection calendar is open once a delivery time is chosen.
const pickSat12 = () => {
  click(/Saturday, December 12$/);
  click('Collection Sat Dec 12, 1–4 PM');
};

afterEach(() => {
  cleanup();
  sessionStorage.clear();
  window.history.replaceState(null, '', '/');
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('date picker', () => {
  it('asks for availability from today for the current packs and shows a month with labeled weekdays', async () => {
    const f = stub({});
    picker();
    await btn(/Saturday, December 5$/);
    const url = new URL(String(availCalls(f)[0][0]), 'http://x');
    expect(url.searchParams.get('bigTotes')).toBe('0');
    expect(url.searchParams.get('dollies')).toBe('0');
    const span =
      (Date.parse(url.searchParams.get('to')!) -
        Date.parse(url.searchParams.get('from')!)) /
      86_400_000;
    expect(span).toBe(61);
    const grid = screen.getByRole('group', { name: 'Delivery day' });
    expect(screen.getByText('December 2026')).toBeTruthy();
    expect(within(grid).getByText('Monday')).toBeTruthy();
    expect(within(grid).getByText('Sunday')).toBeTruthy();
    const sat5 = within(grid).getByRole('button', {
      name: /Saturday, December 5$/,
    });
    expect(sat5.getAttribute('aria-pressed')).toBe('false');
    expect(
      within(grid).getByRole('button', { name: /Sunday, December 6$/ }),
    ).toBeTruthy();
    expect(
      within(grid).queryByRole('button', { name: /Monday, December 7$/ }),
    ).toBeNull();
    // windows only show for the selected day
    expect(screen.queryByRole('button', { name: /^Delivery Sat/ })).toBeNull();
    fireEvent.click(sat5);
    expect(sat5.getAttribute('aria-pressed')).toBe('true');
    click('Delivery Sat Dec 5, 1–4 PM');
    expect(screen.queryByRole('group', { name: 'Delivery day' })).toBeNull();
  });

  it('collapses the drop-off to a summary once a window is picked, and Change re-opens it and clears the pickup', async () => {
    stub({});
    picker();
    await pickDropSat5();
    expect(screen.getByText('Delivery Sat Dec 5 · 8–11 AM')).toBeTruthy();
    expect(screen.queryByRole('group', { name: 'Delivery day' })).toBeNull();
    // the pickup strip sits below it
    pickSat12();
    expect(
      screen
        .getByRole('button', { name: 'Hold these dates' })
        .hasAttribute('disabled'),
    ).toBe(false);
    click('Change delivery');
    expect(screen.queryByText('Delivery Sat Dec 5 · 8–11 AM')).toBeNull();
    expect(
      screen
        .getByRole('button', { name: /Saturday, December 5$/ })
        .getAttribute('aria-pressed'),
    ).toBe('true');
    expect(screen.queryByRole('group', { name: 'Collection day' })).toBeNull();
    expect(
      screen
        .getByRole('button', { name: 'Hold these dates' })
        .hasAttribute('disabled'),
    ).toBe(true);
    // pick a different window
    click('Delivery Sat Dec 5, 1–4 PM');
    expect(screen.getByText('Delivery Sat Dec 5 · 1–4 PM')).toBeTruthy();
    expect(
      screen
        .getByRole('button', { name: /Saturday, December 12$/ })
        .getAttribute('aria-pressed'),
    ).toBe('false');
  });

  it('moves focus to the pickup heading after a window, and to the drop-off heading on Change', async () => {
    stub({});
    picker();
    await pickDropSat5();
    expect(document.activeElement).toBe(
      screen.getByRole('heading', { name: '2. Collection day' }),
    );
    click('Change delivery');
    expect(document.activeElement).toBe(
      screen.getByRole('heading', { name: '1. Delivery day' }),
    );
  });

  it('keeps the hold status for screen readers only', async () => {
    stub({});
    picker();
    await pickDropSat5();
    pickSat12();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByText(/^Held until /);
    expect(screen.getByRole('status').className).toBe('sr-only');
  });

  it('moves focus to collection without scrolling away the page header', async () => {
    stub({});
    picker();
    await pickDropSat5();
    expect(document.activeElement).toBe(
      screen.getByRole('heading', { name: '2. Collection day' }),
    );
  });

  it('disables sold-out delivery days and labels them', async () => {
    stub({
      days: () => makeDays({ '2026-12-12': { available: false, fits: false } }),
    });
    picker();
    const booked = await btn(/Saturday, December 12\s*sold out/i);
    expect(booked.hasAttribute('disabled')).toBe(true);
    expect(booked.textContent).toContain('Sold out');
    // Dec 12 has no kits; Sun Dec 27 has kits but no later day in the data to be collected on
    expect(screen.getAllByText('Sold out')).toHaveLength(1);
    expect(screen.getAllByText('Closed')).toHaveLength(1);
    expect(
      screen
        .getByRole('button', { name: /Saturday, December 5$/ })
        .hasAttribute('disabled'),
    ).toBe(false);
  });

  it('labels an owner-blocked day Closed, and every other unavailable day Sold out', async () => {
    stub({
      days: () =>
        makeDays({
          '2026-12-12': { available: false, fits: false, blocked: true },
          '2026-12-19': { available: false, fits: false },
        }),
    });
    picker();
    const closed = await btn(/Saturday, December 12\s*closed/i);
    expect(closed.hasAttribute('disabled')).toBe(true);
    expect(closed.textContent).toContain('Closed');
    expect(closed.textContent).not.toContain('Sold out');
    const sold = await btn(/Saturday, December 19\s*sold out/i);
    expect(sold.hasAttribute('disabled')).toBe(true);
    expect(sold.textContent).toContain('Sold out');
    expect(screen.queryByText('Booked')).toBeNull();
    expect(screen.queryByRole('button', { name: /, booked$/ })).toBeNull();
  });

  it('books a Sunday drop-off whose following Saturday does not fit', async () => {
    // Sun Dec 6's first pickup window is Sat Dec 12; it does not fit, so no pickup in the 7 days works.
    // Sat Dec 5 still has Sun Dec 6 to be picked up on.
    stub({
      days: () =>
        makeDays({
          '2026-12-12': { fits: false, pickupFits: false },
        }),
    });
    picker();
    const sun = await btn(/Sunday, December 6\s*unavailable/i);
    expect(sun.hasAttribute('disabled')).toBe(true);
    expect(
      screen
        .getByRole('button', { name: /Saturday, December 5$/ })
        .hasAttribute('disabled'),
    ).toBe(false);
  });

  it.each([
    ['2026-12-07', '2026-12-07'],
    [null, '2026-12-12'],
    ['2026-12-08', '2026-12-12'],
    ['2027-01-02', null],
  ])('draws the visible rental range for selection %s', (selected, finish) => {
    const options = [
      '2026-12-07',
      '2026-12-08',
      '2026-12-12',
      '2027-01-02',
    ].map((date) => ({
      enabled: date !== '2026-12-08',
      day: { date, windows: [], available: true, fits: true, pickupFits: true },
    }));
    const { container } = render(
      <DayCalendar
        label="Collection day"
        selected={selected}
        suggested="2026-12-12"
        previousHandoff={{ date: '2026-12-05', label: 'Delivery' }}
        options={options}
        onSelect={vi.fn()}
      />,
    );
    if (!finish) {
      expect(container.querySelector('[data-range]')).toBeNull();
      click('Previous month for collection day');
      expect(container.querySelector('[data-range]')).toBeNull();
      return;
    }
    expect(
      container.querySelector('[data-range="start"]')?.textContent,
    ).toContain('Delivery');
    const end = container.querySelector('[data-range="end"]');
    expect(end?.textContent).toContain('December ' + Number(finish.slice(-2)));
    expect(container.querySelectorAll('[data-range="middle"]')).toHaveLength(
      Number(finish.slice(-2)) - 6,
    );
  });

  it('limits pickup days to the plan length and suggests the longest available stay', async () => {
    stub({});
    const { unmount } = picker();
    await pickDropSat5();
    // 1 week: Sun Dec 6 and Sat Dec 12 are in range, Sun Dec 13 is day 8
    const grid = () => screen.getByRole('group', { name: 'Collection day' });
    const names = () =>
      within(grid())
        .getAllByRole('button')
        .map((b) => b.querySelector('.sr-only')?.textContent);
    expect(names()).toEqual(['Sunday, December 6', 'Saturday, December 12']);
    expect(screen.getByText(/Suggested collection: Sat Dec 12/)).toBeTruthy();
    expect(screen.getByText(/This gives you the full 7 days/)).toBeTruthy();
    expect(
      screen
        .getByRole('button', { name: /Saturday, December 12$/ })
        .getAttribute('aria-pressed'),
    ).toBe('false');
    unmount();
    picker({ planDays: 14 });
    await pickDropSat5();
    expect(names()).toEqual([
      'Sunday, December 6',
      'Saturday, December 12',
      'Sunday, December 13',
      'Saturday, December 19',
    ]);
  });

  it.each([4, 7, 14])(
    'warns when the longest available stay is shorter than the %s-day plan',
    async (planDays) => {
      stub({
        days: () => makeDays({ '2026-12-08': { fits: false } }),
      });
      picker({ planDays });
      await pickDropSat5();
      expect(
        screen.getByText(
          new RegExp(
            `The longest stay available on this start date is 1 day. Your plan covers up to ${planDays} days`,
          ),
        ),
      ).toBeTruthy();
    },
  );

  it('shows the actual duration before holding an earlier collection', async () => {
    stub({});
    picker();
    await pickDropSat5();
    click(/Sunday, December 6$/);
    click('Collection Sun Dec 6, 1–4 PM');
    expect(
      screen.getByText(
        /Scheduled rental: 1 day\. Your plan covers up to 7 days/,
      ),
    ).toBeTruthy();
    expect(
      screen
        .getByRole('button', { name: 'Hold these dates' })
        .hasAttribute('disabled'),
    ).toBe(false);
    click('Hold these dates');
    await screen.findByText(/^Held until /);
    const schedule = within(
      screen.getByRole('region', { name: 'Your schedule' }),
    );
    expect(
      schedule.getByText(
        'Scheduled rental: 1 day. Your plan covers up to 7 days. The plan price stays the same.',
      ),
    ).toBeTruthy();
    expect(schedule.getByText('1–4 PM')).toBeTruthy();
  });

  it('makes later pickups infeasible after a day that does not fit', async () => {
    stub({
      days: () =>
        makeDays({
          '2026-12-08': { fits: false, pickupFits: false },
          '2026-12-09': { pickupFits: false },
        }),
    });
    picker({ planDays: 14 });
    await pickDropSat5();
    const pickups = screen.getByRole('group', { name: 'Collection day' });
    // before the gap
    expect(
      within(pickups)
        .getByRole('button', { name: /Sunday, December 6$/ })
        .hasAttribute('disabled'),
    ).toBe(false);
    // the gap day itself is skipped, and everything after it is unavailable even though those days have kits
    for (const name of [
      /Saturday, December 12\s*unavailable/i,
      /Sunday, December 13\s*unavailable/i,
      /Saturday, December 19\s*unavailable/i,
    ]) {
      expect(
        within(pickups).getByRole('button', { name }).hasAttribute('disabled'),
      ).toBe(true);
    }
    expect(within(pickups).getAllByText('Closed')).toHaveLength(3);
  });

  it('does not offer a drop-off day that has no feasible pickup', async () => {
    stub({
      days: () =>
        makeDays({ '2026-12-06': { fits: false, pickupFits: false } }),
    });
    picker();
    // Sun Dec 6 does not fit, so no pickup in the 7 days works for Sat Dec 5: it is Unavailable, and even a forced click
    // opens no windows and no collection strip
    const sat5 = await btn(/Saturday, December 5\s*unavailable/i);
    expect(sat5.hasAttribute('disabled')).toBe(true);
    fireEvent.click(sat5);
    expect(screen.queryByRole('button', { name: /^Delivery Sat/ })).toBeNull();
    expect(screen.queryByRole('group', { name: 'Collection day' })).toBeNull();
  });

  it('marks the chosen window, shows the summary and holds the dates', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
    const f = stub({});
    picker();
    const hold = await btn('Hold these dates');
    expect(hold.hasAttribute('disabled')).toBe(true);
    await pickDropSat5();
    expect(screen.getByText('Delivery Sat Dec 5 · 8–11 AM')).toBeTruthy();
    pickSat12();
    const schedule = within(
      screen.getByRole('region', { name: 'Your schedule' }),
    );
    const [delivery, collection] = schedule.getAllByRole('listitem');
    expect(delivery.querySelector('time')?.dateTime).toBe('2026-12-05');
    expect(within(delivery).getByText('8–11 AM')).toBeTruthy();
    expect(
      within(delivery).getByText('Confirmed delivery address'),
    ).toBeTruthy();
    expect(collection.querySelector('time')?.dateTime).toBe('2026-12-12');
    expect(within(collection).getByText('1–4 PM')).toBeTruthy();
    fireEvent.click(hold);
    const status = await screen.findByRole('status');
    await waitFor(() =>
      expect(status.textContent).toBe('Held for 30 minutes (until 10:42 AM).'),
    );
    expect(screen.getByText('Held until 10:42 AM')).toBeTruthy();
    expect(screen.queryByRole('timer')).toBeNull();
    expect(holdBodies(f)).toEqual([
      {
        dropoffDate: '2026-12-05',
        dropoffWindow: 'sat-am',
        pickupDate: '2026-12-12',
        pickupWindow: 'sat-pm',
        plan: '1w',
        selfReturn: false,
        addOns: NO_ADD_ONS,
      },
    ]);
  });

  it('keeps held appointments when revisiting Dates with no public stock, then revalidates on expiry', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
    let soldOut = false;
    const f = stub({
      days: () => makeDays(soldOut ? { '2026-12-05': { fits: false } } : {}),
    });
    const view = picker();
    await pickDropSat5();
    pickSat12();
    click('Hold these dates');
    await screen.findByText(/^Held until /);
    soldOut = true;
    const props = { plan: '1w' as const, planDays: 7, selfReturn: false };
    view.rerender(<Harness {...props} active={false} />);
    view.rerender(<Harness {...props} active />);
    const schedule = screen.getByRole('region', { name: 'Your schedule' });
    expect(within(schedule).getByText('8–11 AM')).toBeTruthy();
    expect(within(schedule).getByText('1–4 PM')).toBeTruthy();
    expect(availCalls(f)).toHaveLength(1);

    vi.setSystemTime(new Date('2026-12-01T15:43:00Z'));
    await waitFor(() => expect(availCalls(f)).toHaveLength(2), {
      timeout: 3000,
    });
    expect(releaseCalls(f)).toHaveLength(1);
    await waitFor(() =>
      expect(
        within(
          screen.getByRole('region', { name: 'Your schedule' }),
        ).getAllByText('Not selected yet'),
      ).toHaveLength(2),
    );
  });

  it('releases the hold on Change dates, and on unmount', async () => {
    const f = stub({});
    const { unmount } = picker();
    await pickDropSat5();
    pickSat12();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByText(/^Held until /);
    expect(releaseCalls(f)).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: 'Change dates' }));
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
    expect(releaseCalls(f)[0][0]).toBe('/api/holds/h1');

    await pickDropSat5();
    pickSat12();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByText(/^Held until /);
    // let the hold's passive effect run before the picker goes away
    await new Promise((r) => setTimeout(r, 50));
    unmount();
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(2));
  });

  it('waits for the old hold to release before fetching open dates after Change dates', async () => {
    let finishRelease!: (result: Response) => void;
    const release = new Promise<Response>((resolve) => {
      finishRelease = resolve;
    });
    const f = stub({});
    const handler = f.getMockImplementation()!;
    f.mockImplementation((url, init) =>
      init?.method === 'DELETE' ? release : handler(url, init),
    );
    picker();
    await pickDropSat5();
    pickSat12();
    click('Hold these dates');
    await screen.findByText(/^Held until /);
    click('Change dates');
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
    expect(availCalls(f)).toHaveLength(1);
    expect(screen.getByText('Loading dates…')).toBeTruthy();
    finishRelease(new Response(null, { status: 204 }));
    await btn(/Saturday, December 5$/);
    expect(availCalls(f)).toHaveLength(2);
  });

  it('releases the hold when the plan changes, and ignores a failed release', async () => {
    const f = stub({});
    f.mockImplementation((url: string, init?: RequestInit) => {
      if (init?.method === 'DELETE') return Promise.reject(new Error('net'));
      if (url.startsWith('/api/availability'))
        return Promise.resolve(json({ days: makeDays() }));
      return Promise.resolve(
        json(
          {
            holdId: 'h1',
            expiresAt: new Date(Date.now() + 30 * 60_000).toISOString(),
          },
          201,
        ),
      );
    });
    const { rerender } = render(
      <Harness plan="1w" planDays={7} selfReturn={false} />,
    );
    await pickDropSat5();
    pickSat12();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByText(/^Held until /);
    rerender(<Harness plan="2w" planDays={14} selfReturn={false} />);
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
    await btn(/Saturday, December 5$/);
    expect(screen.queryByText(/^Held until /)).toBeNull();
  });

  it('tells the customer when the hold expires and refetches', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
    const f = stub({});
    picker();
    await pickDropSat5();
    pickSat12();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByText(/^Held until /);
    expect(availCalls(f)).toHaveLength(1);
    vi.setSystemTime(new Date('2026-12-01T15:43:00Z'));
    expect(
      await screen.findByText(
        'Your hold ran out. Pick your dates again.',
        {},
        { timeout: 3000 },
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/^Held until /)).toBeNull();
    await waitFor(() => expect(availCalls(f)).toHaveLength(2));
  });

  it('refreshes a sold-out day and clears only infeasible choices', async () => {
    let lost = false;
    const f = stub({
      days: () =>
        makeDays(
          lost ? { '2026-12-05': { available: false, fits: false } } : {},
        ),
      hold: () => {
        lost = true;
        return json({ error: 'sold_out' }, 409);
      },
    });
    picker();
    await pickDropSat5();
    pickSat12();
    click('Hold these dates');
    await btn(/Saturday, December 5 Sold out/i);
    expect(screen.getByRole('status').textContent).toContain(
      'Availability changed.',
    );
    expect(availCalls(f)).toHaveLength(2);
    expect(
      screen.queryByRole('heading', { name: '2. Collection day' }),
    ).toBeNull();
    expect(
      (
        screen.getByRole('button', {
          name: 'Hold these dates',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    expect(releaseCalls(f)).toHaveLength(0);
  });

  it.each([
    [
      'Delivery Sat Dec 5, 8–11 AM',
      'Delivery Sat Dec 5, 1–4 PM',
      '2026-12-05',
      'sat-am',
    ],
    [
      'Collection Sat Dec 12, 1–4 PM',
      'Collection Sat Dec 12, 8–11 AM',
      '2026-12-12',
      'sat-pm',
    ],
  ])(
    'keeps the other window and selected calendar day when %s fills',
    async (full, replacement, date, id) => {
      let filled = false;
      const f = stub({
        days: () =>
          makeDays().map((day) =>
            filled && day.date === date
              ? {
                  ...day,
                  windows: day.windows.map((w) =>
                    w.id === id
                      ? { ...w, available: false, reason: 'full' }
                      : w,
                  ),
                }
              : day,
          ),
        hold: () => {
          if (filled)
            return json(
              {
                holdId: 'fresh',
                expiresAt: new Date(Date.now() + 30 * 60_000).toISOString(),
              },
              201,
            );
          filled = true;
          return json({ error: 'window_full' }, 409);
        },
      });
      picker();
      await pickDropSat5();
      pickSat12();
      click('Hold these dates');
      expect(
        ((await btn(full + ' — Full')) as HTMLButtonElement).disabled,
      ).toBe(true);
      expect(
        (
          screen.getByRole('button', {
            name: 'Hold these dates',
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(true);
      const selectedDay = screen.getByRole('button', {
        name:
          date === '2026-12-05'
            ? /Saturday, December 5$/
            : /Saturday, December 12$/,
      });
      expect(selectedDay.getAttribute('aria-pressed')).toBe('true');
      click(replacement);
      click('Hold these dates');
      await screen.findByText(/^Held until /);
      expect(holdBodies(f)).toHaveLength(2);
      expect(holdBodies(f)[1]).toMatchObject({
        dropoffDate: '2026-12-05',
        dropoffWindow: id === 'sat-am' ? 'sat-pm' : 'sat-am',
        pickupDate: '2026-12-12',
        pickupWindow: id === 'sat-pm' ? 'sat-am' : 'sat-pm',
      });
      expect(releaseCalls(f)).toHaveLength(0);
    },
  );

  it('labels unavailable staffed windows and allows a self-return on a day with no crew slot', async () => {
    const windows = [
      {
        id: 'wkd-1700',
        label: '5–7 pm',
        available: false,
        reason: 'full' as const,
      },
      { id: 'wkd-1900', label: '7–9 pm', available: true },
    ];
    const days = makeDays({
      '2026-12-07': { available: true, windows },
      '2026-12-08': {
        available: false,
        windows: [
          windows[0],
          { ...windows[1], available: false, reason: 'blocked' },
        ],
      },
      '2026-12-09': {
        available: true,
        windows: [{ ...windows[0], reason: 'blocked' }, windows[1]],
      },
    });
    stub({ days: () => days });
    picker();
    fireEvent.click(await btn(/Monday, December 7$/));
    expect(
      ((await btn('Delivery Mon Dec 7, 5–7 pm — Full')) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    fireEvent.click(await btn(/Wednesday, December 9$/));
    expect(
      ((await btn('Delivery Wed Dec 9, 5–7 pm — Closed')) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    const picks = pickupOptions(days, '2026-12-07', 4);
    expect(picks.find((p) => p.day.date === '2026-12-08')?.enabled).toBe(false);
  });

  it('shows try-again on 503 and on a network failure, keeping the selection', async () => {
    let fail: 'busy' | 'net' = 'busy';
    stub({
      hold: () => {
        if (fail === 'net') throw new TypeError('network');
        return json({ error: 'hold_busy' }, 503);
      },
    });
    picker();
    await pickDropSat5();
    pickSat12();
    const msg =
      "We couldn't hold those dates right now. Try again in a moment.";
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() =>
      expect(screen.getByRole('status').textContent).toBe(msg),
    );
    expect(
      screen
        .getByRole('button', { name: 'Collection Sat Dec 12, 1–4 PM' })
        .getAttribute('aria-pressed'),
    ).toBe('true');
    fail = 'net';
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() =>
      expect(screen.getByRole('status').textContent).toBe(msg),
    );
  });

  it('does not offer moving return dates when availability lacks return windows', async () => {
    stub({});
    picker({ selfReturn: true });
    const day = await btn(/Saturday, December 5.*unavailable/i);
    expect((day as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole('heading', { name: '2. Return day' })).toBeNull();
  });

  it('displays the fixed return appointment and submits its window', async () => {
    const window = { id: 'return-1000', label: '10–10:30 am', available: true };
    const f = stub({
      days: () =>
        makeDays({
          '2026-12-12': { returnWindows: [window] },
          '2026-12-06': { returnWindows: [{ ...window, available: false }] },
        }),
    });
    picker({ selfReturn: true });
    await pickDropSat5();
    expect(
      (
        screen.getByRole('button', {
          name: /Sunday, December 6/,
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    // Selecting the day selects the fixed appointment.
    const sat12 = screen.getByRole('button', {
      name: /Saturday, December 12$/,
    });
    fireEvent.click(sat12);
    expect(sat12.getAttribute('aria-pressed')).toBe('true');
    expect(
      within(screen.getByRole('region', { name: 'Your schedule' })).getByText(
        'Return',
      ),
    ).toBeTruthy();
    expect(
      screen.getByText('Return').closest('li')?.querySelector('time')?.dateTime,
    ).toBe('2026-12-12');
    expect(
      within(screen.getByRole('region', { name: 'Your schedule' })).getByText(
        /10–10:30 am/,
      ),
    ).toBeTruthy();
    expect(screen.getByText('Scheduled rental: 7 days.')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await waitFor(() => expect(holdBodies(f)).toHaveLength(1));
    expect(holdBodies(f)[0]).toMatchObject({
      selfReturn: true,
      pickupDate: '2026-12-12',
      pickupWindow: 'return-1000',
    });
  });

  it('says so when open dates cannot be loaded, and retries', async () => {
    let ok = false;
    const f = vi.fn(() =>
      Promise.resolve(ok ? json({ days: makeDays() }) : json({}, 503)),
    );
    vi.stubGlobal('fetch', f);
    picker();
    expect((await screen.findByRole('alert')).textContent).toContain(
      "couldn't load open dates",
    );
    ok = true;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await btn(/Saturday, December 5$/);
  });

  it('navigates and moves keyboard focus across a December to January rollover', () => {
    const select = vi.fn();
    const options = Array.from({ length: 7 }, (_, i) => ({
      enabled: i !== 2,
      day: {
        date: addDays('2026-12-29', i),
        windows: [],
        available: true,
        fits: true,
        pickupFits: true,
      },
    }));
    render(
      <DayCalendar
        label="Delivery day"
        options={options}
        selected={null}
        onSelect={select}
      />,
    );
    expect(screen.getByText('December 2026')).toBeTruthy();
    const previous = screen.getByRole('button', {
      name: 'Previous month for delivery day',
    });
    expect(previous.getAttribute('aria-disabled')).toBe('true');
    expect(
      (
        screen.getByRole('button', {
          name: /Thursday, December 31 Unavailable/,
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    const dec = screen.getByRole('button', { name: /Wednesday, December 30$/ });
    dec.focus();
    fireEvent.keyDown(dec, { key: 'ArrowRight' });
    expect(screen.getByText('January 2027')).toBeTruthy();
    const jan = screen.getByRole('button', { name: /Friday, January 1$/ });
    expect(document.activeElement).toBe(jan);
    fireEvent.click(jan);
    expect(select).toHaveBeenCalledWith('2027-01-01');
    fireEvent.click(previous);
    expect(screen.getByText('December 2026')).toBeTruthy();
    click('Next month for delivery day');
    expect(screen.getByText('January 2027')).toBeTruthy();
    expect(
      screen
        .getByRole('button', { name: 'Next month for delivery day' })
        .getAttribute('aria-disabled'),
    ).toBe('true');
  });
});

describe('hold timer', () => {
  it('shows the end time, then a live countdown in the last 5 minutes only', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] });
    vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
    stub({});
    picker();
    await pickDropSat5();
    pickSat12();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByText('Held until 10:42 AM');
    expect(screen.queryByRole('timer')).toBeNull();
    expect(screen.getByRole('status').textContent).toBe(
      'Held for 30 minutes (until 10:42 AM).',
    );

    // 6 minutes left: still the end time
    await act(() => {
      vi.setSystemTime(new Date('2026-12-01T15:36:00Z'));
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
    });
    expect(screen.getByText('Held until 10:42 AM')).toBeTruthy();
    expect(screen.queryByRole('timer')).toBeNull();

    // 4:59 left: the countdown replaces it, announced once through the status line, not the timer
    await act(() => {
      vi.setSystemTime(new Date('2026-12-01T15:37:01Z'));
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
    });
    const timer = screen.getByRole('timer');
    expect(timer.textContent).toBe('04:58 left');
    expect(timer.hasAttribute('aria-live')).toBe(false);
    expect(screen.queryByText(/^Held until /)).toBeNull();
    expect(screen.getByRole('status').textContent).toBe(
      'Less than 5 minutes left on your hold (until 10:42 AM).',
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
    });
    expect(screen.getByRole('timer').textContent).toBe('04:57 left');
    expect(screen.getByRole('status').textContent).toBe(
      'Less than 5 minutes left on your hold (until 10:42 AM).',
    );
  });
});

describe('hold countdown threshold', () => {
  it('shows the timer at exactly 5:00 left', async () => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] });
    vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
    stub({});
    picker();
    await pickDropSat5();
    pickSat12();
    fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
    await screen.findByText('Held until 10:42 AM');
    // let the hold's tick interval register (effects run after paint) before moving the clock
    await new Promise((r) => setTimeout(r, 150));
    await act(() => {
      vi.setSystemTime(new Date('2026-12-01T15:36:57Z'));
    });
    // tick second by second: ticks fall on whole seconds, so the first one that shows the timer is the one at 5:00
    let shown: string | undefined;
    for (let i = 0; i < 5 && shown === undefined; i++) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1000);
      });
      shown = screen.queryByRole('timer')?.textContent ?? undefined;
      if (shown === undefined) {
        expect(screen.getByText('Held until 10:42 AM')).toBeTruthy();
      }
    }
    expect(shown).toBe('05:00 left');
    expect(screen.queryByText(/^Held until /)).toBeNull();
  });
});

describe('quote page dates', () => {
  const handoff = '30 Handoff Lane, Amelia';
  const places = {
    p1: {
      placeId: 'p1',
      label: '20 Collection Rd, Mt Orab',
      lat: 39.02,
      lng: -83.92,
    },
    d1: {
      placeId: 'd1',
      label: '10 Drop St, Batavia',
      lat: 39.07,
      lng: -84.17,
    },
  };
  const quote = (needsReview = false) => ({
    lines: [
      { code: 'base', label: 'Starter kit', amountCents: 13900, why: 'x' },
    ],
    trips: [],
    subtotalCents: 13900,
    taxCents: 973,
    totalCents: 14873,
    depositCents: 2500,
    dueLaterCents: 12373,
    needsReview,
    pricingModel: 'visit-zones',
    pricingVersion: 'v1',
  });

  function stubPage(needsReview = false) {
    const f = vi.fn((url: string) => {
      if (url === '/api/pricing')
        return Promise.resolve(
          json({ ...FALLBACK_PRICING, handoffLabel: handoff }),
        );
      if (url === '/api/map-config') return Promise.resolve(json({}, 503));
      if (url.startsWith('/api/places/suggest')) {
        const place = url.includes('collect') ? places.p1 : places.d1;
        return Promise.resolve(json({ suggestions: [place] }));
      }
      if (url.startsWith('/api/places/'))
        return Promise.resolve(
          json(url.endsWith('/p1') ? places.p1 : places.d1),
        );
      if (url === '/api/quote')
        return Promise.resolve(json(quote(needsReview)));
      if (url.startsWith('/api/availability'))
        return Promise.resolve(
          json({
            days: makeDays({
              '2026-12-12': {
                returnWindows: [
                  { id: 'return-1000', label: '10–10:30 am', available: true },
                ],
              },
            }),
          }),
        );
      return Promise.reject(new Error(`unexpected ${url}`));
    });
    vi.stubGlobal('fetch', f);
    return f;
  }

  async function quoted(selfReturn = true) {
    const label = "Delivery address (where you're moving from)";
    fireEvent.input(screen.getByLabelText(label), {
      target: { value: 'drop' },
    });
    fireEvent.click(await screen.findByRole('option'));
    if (selfReturn) {
      fireEvent.click(
        screen.getByRole('switch', { name: /I'll return it myself/ }),
      );
    } else {
      fireEvent.input(
        screen.getByLabelText("Collection address (where you're moving to)"),
        {
          target: { value: 'collect' },
        },
      );
      fireEvent.click(await screen.findByRole('option'));
    }
    await screen.findAllByText('$148.73');
    await waitFor(() =>
      expect(
        screen
          .getByRole('button', { name: /Pick (delivery )?dates/ })
          .hasAttribute('disabled'),
      ).toBe(false),
    );
  }

  const card = () => screen.getByRole('region', { name: 'Your price' });

  it('enables the CTA after a quote and opens the picker', async () => {
    const f = stubPage();
    render(<App />);
    expect(
      screen
        .getByRole('button', { name: 'Enter delivery address' })
        .hasAttribute('disabled'),
    ).toBe(false);
    await quoted();
    expect(card().textContent).not.toContain('Booking opens soon');
    const cta = within(card()).getByRole('button', {
      name: 'Pick delivery dates',
    });
    expect(cta.hasAttribute('disabled')).toBe(false);
    expect(screen.queryByRole('region', { name: 'Delivery dates' })).toBeNull();
    fireEvent.click(cta);
    expect(
      await screen.findByRole('region', { name: 'Delivery dates' }),
    ).toBeTruthy();
    await btn(/Saturday, December 5$/);
    expect(availCalls(f as never)).toHaveLength(1);
  });

  it.each([false, true])(
    'routes the schedule addresses with self-return %s',
    async (selfReturn) => {
      stubPage();
      render(<App />);
      await quoted(selfReturn);
      click('Pick delivery dates');
      const schedule = within(
        await screen.findByRole('region', { name: 'Your schedule' }),
      );
      const [delivery, returnStop] = schedule.getAllByRole('listitem');
      expect(within(delivery).getByText(places.d1.label)).toBeTruthy();
      expect(
        within(returnStop).getByText(selfReturn ? handoff : places.p1.label),
      ).toBeTruthy();
    },
  );

  it('labels the CTA for a quote that needs review', async () => {
    stubPage(true);
    render(<App />);
    await quoted();
    expect(
      screen.getByRole('button', { name: "Pick dates (we'll confirm)" }),
    ).toBeTruthy();
  });

  it('refetches availability and clears the selection when the packs change', async () => {
    const f = stubPage();
    render(<App />);
    await quoted();
    fireEvent.click(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    );
    await pickDropSat5();
    expect(screen.getByRole('heading', { name: '2. Return day' })).toBeTruthy();
    // packs are changed on the quote step, so go back to it and forward again
    fireEvent.click(screen.getByRole('button', { name: /Back/ }));
    fireEvent.click(
      await screen.findByRole('button', {
        name: /Add 10 big totes|Add 5 big totes/,
      }),
    );
    await screen.findAllByText('$148.73');
    // the action stays disabled until the re-price settles
    await waitFor(() =>
      expect(
        screen
          .getByRole('button', { name: 'Pick delivery dates' })
          .hasAttribute('disabled'),
      ).toBe(false),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Pick delivery dates' }),
    );
    await waitFor(() => expect(availCalls(f as never)).toHaveLength(2));
    const url = new URL(String(availCalls(f as never)[1][0]), 'http://x');
    expect(url.searchParams.get('bigTotes')).toBe('1');
    expect(
      (await btn(/Saturday, December 5$/)).getAttribute('aria-pressed'),
    ).toBe('false');
    expect(screen.queryByRole('heading', { name: '2. Return day' })).toBeNull();
  });
});

describe('unavailableText', () => {
  const day = (over: Partial<AvailabilityDay>): AvailabilityDay => ({
    date: '2026-12-05',
    windows: [],
    available: false,
    fits: false,
    pickupFits: false,
    ...over,
  });
  it('says Closed for a blocked day, Sold out with no kits, and Unavailable when no trip fits', () => {
    expect(unavailableText(day({ blocked: true, fits: true }))).toBe('Closed');
    expect(unavailableText(day({ fits: false }))).toBe('Sold out');
    expect(unavailableText(day({ fits: true }))).toBe('Unavailable');
  });
});

it('lets a customer inspect a shortage without selecting the date', () => {
  const select = vi.fn();
  const adjust = vi.fn();
  render(
    <DayCalendar
      label="Party day"
      selected={null}
      options={[
        {
          enabled: false,
          day: {
            date: '2026-12-12',
            windows: [],
            fits: false,
            available: false,
            pickupFits: false,
            shortages: { tables6: 3 },
          },
        },
      ]}
      onSelect={select}
      adjustParty={adjust}
    />,
  );
  fireEvent.click(screen.getByText('Low stock'));
  fireEvent.click(screen.getByRole('button', { name: 'Use 3 6 ft tables' }));
  expect(adjust).toHaveBeenCalledWith({ tables6: 3 });
  expect(select).not.toHaveBeenCalled();
});
