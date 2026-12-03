import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/preact';
import { App } from '../App';
import { paymentReturnURL, restoreBalanceManage } from './balancePayment';
import {
  resetTracking,
  track,
  type AvailabilityDay,
  type ManageBooking,
} from '../api';
import { resetSource } from '../source';

vi.mock('../shared/map', () => ({
  createMap: () => ({ setTrips() {}, fitToContent() {}, destroy() {} }),
}));

const TOKEN = 'tok_abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const view = (over: Partial<ManageBooking> = {}): ManageBooking => ({
  firstName: 'Dana',
  status: 'confirmed',
  plan: '1w',
  dropoffDate: '2026-12-12',
  dropoffWindow: 'sat-am',
  dropoffWindowLabel: 'Sat 8–11 AM',
  pickupDate: '2026-12-19',
  pickupWindow: 'sat-pm',
  pickupWindowLabel: 'Sat 1–4 PM',
  packs: { bigTotes: 25, smallTotes: 5, dollies: 1 },
  addOns: { bigTotes: 1, smallTotes: 0, dollies: 0 },
  heldDays: [
    '2026-12-12',
    '2026-12-13',
    '2026-12-14',
    '2026-12-15',
    '2026-12-16',
    '2026-12-17',
    '2026-12-18',
    '2026-12-19',
    '2026-12-20',
  ],
  dropoffLabel: '10 Drop St, Batavia',
  pickupLabel: '20 Pick Rd, Mt Orab',
  selfPickup: false,
  selfReturn: false,
  depositCents: 2500,
  depositPaid: true,
  dueLaterCents: 13200,
  balanceCents: 13200,
  balanceStatus: 'due',
  canPayBalance: false,
  reschedulesUsed: 0,
  reschedulesLeft: 2,
  canReschedule: true,
  canCancel: true,
  cancelRefundCents: 2500,
  cancelPolicyText:
    'Cancel 72+ hours before delivery for a full $25 refund. Inside 72 hours the deposit is kept.',
  ...over,
});

// 2026-12-03 (Thu) through 2026-12-27. Saturdays have two windows, Sundays one. The booking's own days are booked.
function days(): AvailabilityDay[] {
  return Array.from({ length: 25 }, (_, i) => {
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

    const ok = windows.length > 0;
    return {
      date,
      windows,
      available: ok,
      fits: true,
      pickupFits: true,
      returnWindows: [
        { id: 'return-1000', label: '10–10:30 am', available: true },
      ],
    };
  });
}

type Call = { method: string; url: string; body?: Record<string, unknown> };
type Handler = (call: Call) => Response;

function stub(routes: Record<string, Handler | Response>) {
  const calls: Call[] = [];
  const events: string[] = [];
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    if (url === '/api/events') {
      events.push(String(init?.body));
      return Promise.resolve(new Response(null, { status: 204 }));
    }
    const call: Call = {
      method: init?.method ?? 'GET',
      url,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    };
    calls.push(call);
    const path = url.split('?')[0];
    const r = routes[`${call.method} ${path}`];
    if (!r) return Promise.resolve(json({ error: 'not_found' }, 404));
    return Promise.resolve(typeof r === 'function' ? r(call) : r.clone());
  });
  return { calls, events };
}

const MANAGE = `/api/manage/${TOKEN}`;

function open(extra = '') {
  window.history.replaceState(null, '', `/?manage=${TOKEN}${extra}`);
  return render(<App />);
}

afterEach(() => {
  cleanup();
  resetTracking();
  resetSource();
  vi.unstubAllGlobals();
  sessionStorage.clear();
  window.history.replaceState(null, '', '/');
});

const click = (name: string | RegExp, role = 'button') =>
  fireEvent.click(screen.getByRole(role, { name }));

async function pickNewDates() {
  click('Change dates');
  await screen.findByRole('heading', { name: 'Change dates' });
  const chip = await screen.findByRole('button', {
    name: /Saturday, December 5$/,
  });
  fireEvent.click(chip);
  fireEvent.click(
    screen.getByRole('button', { name: 'Delivery Sat Dec 5, 8–11 AM' }),
  );
  fireEvent.click(
    await screen.findByRole('button', { name: /Saturday, December 12$/ }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: 'Collection Sat Dec 12, 1–4 PM' }),
  );
}

describe('manage page', () => {
  it('does not text on open and only reveals a booking after explicit verification', async () => {
    let verified = false;
    const { calls } = stub({
      [`GET ${MANAGE}`]: () =>
        verified ? json(view()) : json({ error: 'verification_required' }, 401),
      [`POST ${MANAGE}/send-code`]: json(
        { challengeId: 'fixture', expiresIn: 600, resendAfter: 30 },
        202,
      ),
      [`POST ${MANAGE}/verify-code`]: ({ body }) => {
        if (body?.code !== '654321')
          return json({ error: 'invalid_code' }, 401);
        verified = true;
        return new Response(null, { status: 204 });
      },
      [`POST ${MANAGE}/logout`]: () => {
        verified = false;
        return new Response(null, { status: 204 });
      },
    });
    open();
    await screen.findByRole('heading', { name: 'Sign in by text' });
    expect(calls.map(({ method, url }) => [method, url])).toEqual([
      ['GET', MANAGE],
    ]);
    expect(screen.queryByText('Hi Dana')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Cancel booking' })).toBeNull();
    fireEvent.input(screen.getByLabelText('Phone number on your booking'), {
      target: { value: '5135550100' },
    });
    click('Text me a code');
    const code = await screen.findByLabelText('One-time code');
    fireEvent.input(code, { target: { value: '123456' } });
    click('Verify code');
    await screen.findByText(/code didn’t work/);
    expect(screen.queryByText('Hi Dana')).toBeNull();
    fireEvent.input(code, { target: { value: '654321' } });
    click('Verify code');
    await screen.findByText('Hi Dana');
    expect(calls.find(({ url }) => url.endsWith('/send-code'))?.body).toEqual({
      phone: '5135550100',
    });
    expect(
      calls.filter(({ url }) => url.endsWith('/verify-code')).at(-1)?.body,
    ).toEqual({ phone: '5135550100', challengeId: 'fixture', code: '654321' });
    click('Sign out');
    await screen.findByRole('heading', { name: 'Sign in by text' });
    expect(screen.queryByText('Hi Dana')).toBeNull();
  });

  it('shows the trip, money and status, and nothing private', async () => {
    stub({ [`GET ${MANAGE}`]: json(view()) });
    const { container } = open();
    expect(await screen.findByText('Hi Dana')).toBeTruthy();
    expect(screen.getByRole('heading', { name: 'Your booking' })).toBeTruthy();
    expect(screen.getByText('Confirmed')).toBeTruthy();
    expect(screen.getByText('Sat Dec 12, 8–11 AM')).toBeTruthy();
    expect(screen.getByText('Sat Dec 19, 1–4 PM')).toBeTruthy();
    expect(screen.getByText('25 big totes, 1 dolly')).toBeTruthy();
    expect(screen.getByText('10 Drop St, Batavia')).toBeTruthy();
    expect(screen.getByText('20 Pick Rd, Mt Orab')).toBeTruthy();
    expect(screen.getByText('Paid')).toBeTruthy();
    expect(screen.getByText('$25.00')).toBeTruthy();
    expect(screen.getByText('Remaining')).toBeTruthy();
    expect(screen.getByText('$132.00')).toBeTruthy();
    const text = container.textContent ?? '';
    expect(text).not.toMatch(/@|\d{3}-\d{4}|lat|lng|39\.0/);
    // the footer carries Terms and Privacy
    expect(screen.getByRole('link', { name: 'Terms' })).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Privacy' })).toBeTruthy();
  });

  it('uses the server payment totals and offers the current booking calendar', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({
          reference: 'DW-1234567890',
          totalCents: 16019,
          paidCents: 2500,
          remainingCents: 13519,
          deliverySlot: {
            start: '2026-12-12T13:00:00Z',
            end: '2026-12-12T16:00:00Z',
          },
          collectionSlot: {
            start: '2026-12-19T18:00:00Z',
            end: '2026-12-19T21:00:00Z',
          },
        }),
      ),
    });
    open();
    const calendar = await screen.findByRole<HTMLAnchorElement>('link', {
      name: 'Add to calendar',
    });
    expect(screen.getByText('DW-1234567890')).toBeTruthy();
    expect(
      screen
        .getByText('Confirmed')
        .closest('[data-status]')
        ?.getAttribute('data-status'),
    ).toBe('confirmed');
    const payment = screen.getByRole('region', { name: 'Payment' });
    expect(payment.textContent).toContain(
      'Total$160.19Paid$25.00Remaining$135.19',
    );
    expect(
      within(payment).getByText(/We normally charge \$135\.19 /),
    ).toBeTruthy();
    expect(within(payment).queryByText(/\$132\.00/)).toBeNull();
    expect(calendar.download).toBe('DW-1234567890.ics');
    expect(decodeURIComponent(calendar.href)).toContain(
      'DTSTART:20261219T180000Z',
    );
  });

  it('shows a paid balance without a pay button', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({ balanceStatus: 'paid', balanceCents: 13200 }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText('Paid in full.')).toBeTruthy();
    expect(screen.getByText('$0.00')).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Pay balance/ })).toBeNull();
    expect(screen.queryByText(/We normally charge/)).toBeNull();
  });

  it('does not announce a charge when the server reports no remaining balance', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({ totalCents: 2500, paidCents: 2500, remainingCents: 0 }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText('$0.00')).toBeTruthy();
    expect(screen.queryByText(/We normally charge/)).toBeNull();
  });

  it('opens the Stripe Payment Element lazily and confirms the pinned intent', async () => {
    const mount = vi.fn();
    const destroy = vi.fn();
    const create = vi.fn(() => ({ mount, destroy }));
    const elements = vi.fn(() => ({ create }));
    let paid = false;
    const confirmPayment = vi.fn(async () => {
      paid = true;
      return { paymentIntent: { status: 'succeeded' } };
    });
    const stripe = vi.fn(() => ({ elements, confirmPayment }));
    vi.stubGlobal('Stripe', stripe);
    const { calls } = stub({
      [`GET ${MANAGE}`]: () =>
        json(
          view({
            balanceStatus: paid ? 'paid' : 'failed',
            canPayBalance: !paid,
          }),
        ),
      [`POST ${MANAGE}/pay-balance`]: json({
        clientSecret: 'pi_example_secret_test',
        status: 'requires_payment_method',
        publishableKey: 'pk_test_example',
        fake: false,
      }),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(stripe).not.toHaveBeenCalled();
    click('Pay balance $132.00');
    const pay = await screen.findByRole('button', { name: 'Pay $132.00' });
    await waitFor(() => expect(mount).toHaveBeenCalled());
    expect(elements).toHaveBeenCalledWith({
      clientSecret: 'pi_example_secret_test',
    });
    expect(window.location.search).toBe('?balanceReturn=1');
    fireEvent.submit(pay.closest('form')!);
    await screen.findByText('Paid in full.');
    expect(confirmPayment).toHaveBeenCalledWith(
      expect.objectContaining({
        confirmParams: {
          return_url: `${window.location.origin}/?balanceReturn=1`,
        },
        redirect: 'if_required',
      }),
    );
    await waitFor(() => expect(destroy).toHaveBeenCalled());
    expect(calls.filter((c) => c.url.endsWith('/pay-balance'))).toHaveLength(1);
  });

  it('restores the booking on a Stripe redirect without keeping query credentials', async () => {
    paymentReturnURL(TOKEN);
    window.history.replaceState(
      null,
      '',
      '/?balanceReturn=1&payment_intent_client_secret=secret',
    );
    const { events } = stub({
      [`GET ${MANAGE}`]: json(view({ balanceStatus: 'paid' })),
    });
    render(<App />);
    await screen.findByText('Paid in full.');
    expect(window.location.search).toBe('?balanceReturn=1');
    expect(events).toEqual([]);
  });

  it('still opens Stripe when session storage rejects writes', async () => {
    const handleNextAction = vi.fn(async () => ({
      paymentIntent: { status: 'processing' },
    }));
    vi.stubGlobal(
      'Stripe',
      vi.fn(() => ({ handleNextAction })),
    );
    stub({
      [`GET ${MANAGE}`]: json(
        view({ balanceStatus: 'action_required', canPayBalance: true }),
      ),
      [`POST ${MANAGE}/pay-balance`]: json({
        clientSecret: 'pi_example_secret_test',
        status: 'requires_action',
        publishableKey: 'pk_test_example',
      }),
    });
    const storage = vi
      .spyOn(Storage.prototype, 'setItem')
      .mockImplementation(() => {
        throw new DOMException('Storage unavailable', 'SecurityError');
      });
    try {
      open();
      await screen.findByText('Hi Dana');
      click('Pay balance $132.00');
      const approve = await screen.findByRole('button', {
        name: 'Approve saved card',
      });
      expect(window.location.search).toBe('?balanceReturn=1');
      expect(screen.queryByLabelText('Card details')).toBeNull();
      fireEvent.submit(approve.closest('form')!);
      await screen.findByText(
        'Payment submitted. Refresh in a moment to check its status.',
      );
      expect(handleNextAction).toHaveBeenCalledWith({
        clientSecret: 'pi_example_secret_test',
      });
    } finally {
      storage.mockRestore();
    }
  });

  it('clears the return token when authentication fails or the form closes', async () => {
    const handleNextAction = vi.fn(async () => ({
      error: { type: 'card_error' },
    }));
    vi.stubGlobal(
      'Stripe',
      vi.fn(() => ({ handleNextAction })),
    );
    stub({
      [`GET ${MANAGE}`]: json(
        view({ balanceStatus: 'action_required', canPayBalance: true }),
      ),
      [`POST ${MANAGE}/pay-balance`]: json({
        clientSecret: 'pi_example_secret_test',
        status: 'requires_action',
        publishableKey: 'pk_test_example',
      }),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Pay balance $132.00');
    const approve = await screen.findByRole('button', {
      name: 'Approve saved card',
    });
    expect(restoreBalanceManage()).toBe(TOKEN);
    fireEvent.submit(approve.closest('form')!);
    await screen.findByText(/payment hasn't been confirmed/);
    expect(restoreBalanceManage()).toBeNull();
    click('Close payment');
    click('Pay balance $132.00');
    await screen.findByRole('button', { name: 'Approve saved card' });
    expect(restoreBalanceManage()).toBe(TOKEN);
    click('Close payment');
    expect(restoreBalanceManage()).toBeNull();
  });

  it('completes a test payment without loading Stripe', async () => {
    let paid = false;
    const stripe = vi.fn();
    vi.stubGlobal('Stripe', stripe);
    stub({
      [`GET ${MANAGE}`]: () =>
        json(
          view({
            balanceStatus: paid ? 'paid' : 'action_required',
            canPayBalance: !paid,
          }),
        ),
      [`POST ${MANAGE}/pay-balance`]: json({
        clientSecret: 'pi_fake_secret',
        status: 'requires_action',
        fake: true,
      }),
      [`POST ${MANAGE}/pay-balance/fake`]: () => {
        paid = true;
        return json({ status: 'paid' });
      },
    });
    open();
    await screen.findByText('Hi Dana');
    click('Pay balance $132.00');
    const pay = await screen.findByRole('button', { name: 'Pay $132.00' });
    fireEvent.submit(pay.closest('form')!);
    await screen.findByText('Paid in full.');
    expect(stripe).not.toHaveBeenCalled();
  });

  it.each([
    [502, 'payments_unavailable', /couldn't start the payment/],
    [409, 'wrong_status', /nothing to pay right now/],
    [404, 'not_found', /link isn't valid or has expired/],
    [429, 'rate_limited', /Too many tries/],
  ])(
    'explains why a balance payment could not start (%i)',
    async (status, code, message) => {
      stub({
        [`GET ${MANAGE}`]: json(
          view({ balanceStatus: 'action_required', canPayBalance: true }),
        ),
        [`POST ${MANAGE}/pay-balance`]: json({ error: code }, status),
      });
      open();
      await screen.findByText('Hi Dana');
      expect(screen.getByRole('alert').textContent).toMatch(/bank needs you/);
      click(/Pay balance/);
      expect(await screen.findByText(message)).toBeTruthy();
      expect(
        (
          screen.getByRole('button', {
            name: /Pay balance/,
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(false);
    },
  );

  it('keeps the token in the URL', async () => {
    stub({ [`GET ${MANAGE}`]: json(view()) });
    open();
    await screen.findByText('Hi Dana');
    expect(window.location.search).toBe(`?manage=${TOKEN}`);
    expect(
      screen.getByRole('link', { name: 'Daywagon home' }).getAttribute('href'),
    ).toBe('/?home=1');
    expect(
      screen.queryByRole('navigation', { name: 'Page sections' }),
    ).toBeNull();
  });

  it('shows a self-pickup trip with the handoff', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({
          selfPickup: true,
          dropoffLabel: undefined,
          handoff: {
            label: 'Amelia hub',
            address: '1 Hub Way, Amelia',
            instructions: 'Ring the bell',
          },
        }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText('Pick-up')).toBeTruthy();
    expect(screen.getByText('Amelia hub')).toBeTruthy();
    expect(screen.getAllByText('Amelia hub')).toHaveLength(1);
    expect(screen.getByText('1 Hub Way, Amelia')).toBeTruthy();
    expect(screen.getByText('Ring the bell')).toBeTruthy();
    expect(screen.getByText('Remaining')).toBeTruthy();
  });

  it('shows the hub instructions for delivery followed by customer return', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({
          selfReturn: true,
          pickupWindowLabel: '',
          pickupLabel: undefined,
          handoff: {
            label: 'Return hub',
            address: '1 Hub Way',
            instructions: 'Enter through the side gate.',
          },
        }),
      ),
    });
    open();
    expect(await screen.findByText('Return hub')).toBeTruthy();
    expect(screen.getByText('Enter through the side gate.')).toBeTruthy();
    expect(screen.getByText('1 Hub Way')).toBeTruthy();
    expect(screen.getByText('10 Drop St, Batavia')).toBeTruthy();
    expect(screen.getByText('Return by')).toBeTruthy();
  });

  it.each(['pending_review', 'awaiting_payment'] as const)(
    'shows the moving return appointment without a calendar slot when %s',
    async (status) => {
      stub({
        [`GET ${MANAGE}`]: json(
          view({
            status,
            selfReturn: true,
            pickupWindow: 'return-1000',
            pickupWindowLabel: '10–10:30 am',
            collectionSlot: undefined,
          }),
        ),
      });
      open();
      expect(
        await screen.findByText('Return', { selector: 'dt' }),
      ).toBeTruthy();
      expect(screen.getByText(/10–10:30 am/, { selector: 'dd' })).toBeTruthy();
      expect(screen.queryByText('Return by')).toBeNull();
    },
  );

  it('returns keyboard focus to the action after closing a booking change', async () => {
    stub({ [`GET ${MANAGE}`]: json(view()) });
    open();
    const action = await screen.findByRole('button', {
      name: 'Cancel booking',
    });
    fireEvent.click(action);
    const heading = await screen.findByRole('heading', {
      name: 'Cancel this booking?',
    });
    expect(document.activeElement).toBe(heading);
    click('Keep my booking');
    expect(document.activeElement).toBe(
      screen.getByRole('button', { name: 'Cancel booking' }),
    );
  });

  it('says what the reschedule allowance is', async () => {
    stub({ [`GET ${MANAGE}`]: json(view({ reschedulesLeft: 1 })) });
    open();
    await screen.findByText('Hi Dana');
    expect(
      screen.getByText(
        /Free\. You can change dates 1 more time, up to 72 hours before delivery\./,
      ),
    ).toBeTruthy();
  });

  it('shows 404 and 429 as plain errors', async () => {
    stub({ [`GET ${MANAGE}`]: json({ error: 'not_found' }, 404) });
    open();
    expect(
      await screen.findByText(
        "This link isn't valid or has expired. Text us and we'll help.",
      ),
    ).toBeTruthy();
    cleanup();
    stub({ [`GET ${MANAGE}`]: json({ error: 'too_many_attempts' }, 429) });
    open();
    expect(
      await screen.findByText('Too many tries. Wait a few minutes.'),
    ).toBeTruthy();
  });

  it.each([
    [
      { canReschedule: false, reschedulesLeft: 0 },
      /You've used all your free date changes/,
    ],
    [
      { canReschedule: false, reschedulesLeft: 2, canCancel: true },
      /less than 72 hours before your delivery/,
    ],
    [
      { canReschedule: false, status: 'pending_review' as const },
      /still reviewing your trip/,
    ],
    [
      { canReschedule: false, status: 'delivered' as const, canCancel: false },
      /already under way/,
    ],
  ])('explains why dates cannot change (%#)', async (over, re) => {
    stub({ [`GET ${MANAGE}`]: json(view(over)) });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText(re)).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Change dates' })).toBeNull();
  });

  it('hides both buttons for a cancelled booking', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({ status: 'cancelled', canReschedule: false, canCancel: false }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText('Cancelled')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Cancel booking' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Change dates' })).toBeNull();
  });
});

describe('money, refund and wording', () => {
  it('shows the cancel-by date and how the balance is collected', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({ cancelDeadline: '2026-12-09T09:00:00-05:00' }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(
      screen.getByText(
        /We normally charge \$132\.00 within one business day after we deliver/,
      ),
    ).toBeTruthy();
    expect(screen.getAllByText('Wed Dec 9, 9 AM').length).toBeGreaterThan(0);
  });

  it('shows the refund outcome on a cancelled booking', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({
          status: 'cancelled',
          canCancel: false,
          canReschedule: false,
          refund: { cents: 2500, kept: false, failed: false },
          balanceCents: 7400,
          balanceRefundStatus: 'refunded',
        }),
      ),
    });
    open();
    expect(
      await screen.findByText(/\$25\.00 refunded to your original card/),
    ).toBeTruthy();
    expect(
      screen.getByText('$74.00 balance refunded to your original card.'),
    ).toBeTruthy();
    expect(screen.queryByText(/is charged to your card/)).toBeNull();
  });

  it.each([
    ['pending', /Your balance refund is pending/],
    ['owed', /Your balance refund is pending/],
    ['failed', /couldn't confirm your balance refund/],
  ])('does not claim a %s balance refund was sent', async (status, message) => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({
          status: 'cancelled',
          refund: { cents: 1200, kept: false, failed: false, pending: true },
          balanceCents: 7400,
          balanceRefundStatus: status,
        }),
      ),
    });
    open();
    expect(await screen.findByText(message)).toBeTruthy();
    expect(screen.getByText('Your deposit refund is pending.')).toBeTruthy();
    expect(screen.queryByText(/refunded to your original card/)).toBeNull();
  });

  it('explains that a late cancellation kept the deposit, and a failed refund needs us', async () => {
    const gone = {
      status: 'cancelled' as const,
      canCancel: false,
      canReschedule: false,
    };
    stub({
      [`GET ${MANAGE}`]: json(
        view({ ...gone, refund: { cents: 0, kept: true, failed: false } }),
      ),
    });
    open();
    expect(
      await screen.findByText(
        'Your $25.00 deposit was kept because the booking was cancelled after the free-cancellation deadline.',
      ),
    ).toBeTruthy();
    cleanup();
    stub({
      [`GET ${MANAGE}`]: json(
        view({ ...gone, refund: { cents: 2500, kept: false, failed: true } }),
      ),
    });
    open();
    expect(
      await screen.findByText(/couldn't confirm your \$25\.00 deposit refund/),
    ).toBeTruthy();
  });

  it('never says delivery for a self-pickup booking', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({
          selfPickup: true,
          status: 'delivered',
          dropoffLabel: undefined,
          cancelPolicyText:
            'Cancel 72+ hours before pick-up for a full $25 refund.',
          canPayBalance: false,
        }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByText('Picked up')).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/deliver/i);
  });

  it('says Balance paid after paying the balance', async () => {
    let paid = false;
    stub({
      [`GET ${MANAGE}`]: () =>
        json(
          view({
            balanceStatus: paid ? 'paid' : 'action_required',
            canPayBalance: !paid,
          }),
        ),
      [`POST ${MANAGE}/pay-balance`]: json({
        clientSecret: 'pi_fake_secret',
        status: 'requires_action',
        fake: true,
      }),
      [`POST ${MANAGE}/pay-balance/fake`]: () => {
        paid = true;
        return json({ status: 'paid' });
      },
    });
    open();
    await screen.findByText('Hi Dana');
    click('Pay balance $132.00');
    const pay = await screen.findByRole('button', { name: 'Pay $132.00' });
    fireEvent.submit(pay.closest('form')!);
    expect(
      await screen.findByText(/Balance paid\. We charged \$132\.00/),
    ).toBeTruthy();
  });
});

describe('stale tabs', () => {
  it('reads the booking again when the tab becomes visible', async () => {
    let n = 0;
    stub({
      [`GET ${MANAGE}`]: () =>
        json(
          n++ === 0
            ? view()
            : view({
                status: 'cancelled',
                canCancel: false,
                canReschedule: false,
              }),
        ),
    });
    open();
    await screen.findByText('Hi Dana');
    expect(screen.getByRole('button', { name: 'Cancel booking' })).toBeTruthy();
    document.dispatchEvent(new Event('visibilitychange'));
    await screen.findByText('Cancelled');
    expect(screen.queryByRole('button', { name: 'Cancel booking' })).toBeNull();
  });

  // A GET whose answers are held until the test sends them, in any order.
  function heldReads() {
    const pending: ((r: Response) => void)[] = [];
    let reads = 0;
    vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
      if (url === '/api/events')
        return Promise.resolve(new Response(null, { status: 204 }));
      if (url === MANAGE && (init?.method ?? 'GET') === 'GET') {
        reads++;
        if (reads === 1) return Promise.resolve(json(view()));
        return new Promise<Response>((r) => pending.push(r));
      }
      return Promise.resolve(json({ error: 'not_found' }, 404));
    });
    return { pending, reads: () => reads };
  }
  const gone = () =>
    view({ status: 'cancelled', canCancel: false, canReschedule: false });

  it('closes an open cancel form when the refreshed booking was cancelled', async () => {
    const { pending } = heldReads();
    open();
    await screen.findByText('Hi Dana');
    // The form opens from a fresh read.
    click('Cancel booking');
    await waitFor(() => expect(pending).toHaveLength(1));
    pending[0]!(json(view()));
    await screen.findByRole('button', { name: 'Yes, cancel my booking' });
    // The tab comes back and the read shows it was cancelled meanwhile.
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => expect(pending).toHaveLength(2));
    pending[1]!(json(gone()));
    await screen.findByText('Cancelled');
    await waitFor(() =>
      expect(
        screen.queryByRole('button', { name: 'Yes, cancel my booking' }),
      ).toBeNull(),
    );
    expect(
      screen.getByText(/This booking has been cancelled, so nothing more/),
    ).toBeTruthy();
  });

  it('closes an open change form the refreshed booking disallows', async () => {
    const { pending } = heldReads();
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    await waitFor(() => expect(pending).toHaveLength(1));
    pending[0]!(json(view()));
    await screen.findByRole('heading', { name: 'Change dates' });
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => expect(pending).toHaveLength(2));
    pending[1]!(json(view({ canReschedule: false, reschedulesLeft: 0 })));
    await waitFor(() =>
      expect(
        screen.queryByRole('heading', { name: 'Change dates' }),
      ).toBeNull(),
    );
    expect(
      screen.getByText(/Your booking changed since this page loaded/),
    ).toBeTruthy();
  });

  it('drops a superseded action read, so a slow Cancel click never replaces a newer Change dates form', async () => {
    const { pending } = heldReads();
    open();
    await screen.findByText('Hi Dana');
    click('Cancel booking');
    await waitFor(() => expect(pending).toHaveLength(1));
    click('Change dates');
    await waitFor(() => expect(pending).toHaveLength(2));
    // The newer read answers first and opens its form; the older answer arrives late.
    pending[1]!(json(view()));
    await screen.findByRole('heading', { name: 'Change dates' });
    pending[0]!(json(view()));
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.getByRole('heading', { name: 'Change dates' })).toBeTruthy();
    expect(
      screen.queryByRole('button', { name: 'Yes, cancel my booking' }),
    ).toBeNull();
  });

  it('starts one read for rapid tab switches', async () => {
    const { pending, reads } = heldReads();
    open();
    await screen.findByText('Hi Dana');
    for (let i = 0; i < 4; i++)
      document.dispatchEvent(new Event('visibilitychange'));
    expect(reads()).toBe(2);
    pending[0]!(json(view()));
    await waitFor(() => expect(pending).toHaveLength(1));
    // The first read is done, so the next switch reads again.
    await new Promise((r) => setTimeout(r, 0));
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => expect(reads()).toBe(3));
  });

  it('ignores an older read that answers after a newer one', async () => {
    const { pending } = heldReads();
    open();
    await screen.findByText('Hi Dana');
    // A tab-switch read goes out, then a Cancel booking click makes a newer read.
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => expect(pending).toHaveLength(1));
    click('Cancel booking');
    await waitFor(() => expect(pending).toHaveLength(2));
    // The newer read answers first: cancelled. The older one, still showing it confirmed, lands last and must not win.
    pending[1]!(json(gone()));
    await screen.findByText('Cancelled');
    pending[0]!(json(view()));
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.getByText('Cancelled')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Cancel booking' })).toBeNull();
  });

  it('checks the booking before opening Change dates and does not open it when it is gone', async () => {
    let n = 0;
    stub({
      [`GET ${MANAGE}`]: () =>
        json(
          n++ === 0
            ? view()
            : view({
                status: 'cancelled',
                canCancel: false,
                canReschedule: false,
              }),
        ),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    expect(
      await screen.findByText(/has been cancelled, so nothing more/),
    ).toBeTruthy();
    expect(screen.queryByRole('heading', { name: 'Change dates' })).toBeNull();
  });
});

describe('reschedule', () => {
  const routes = (post: Handler, get = json(view())) => ({
    [`GET ${MANAGE}`]: get,
    [`GET ${MANAGE}/availability`]: () => json({ days: days() }),
    [`POST ${MANAGE}/reschedule`]: post,
  });

  it('limits a four-day reschedule to four calendar days after delivery', async () => {
    const windows = [{ id: 'wkd-1700', label: '5–7 pm' }];
    stub({
      [`GET ${MANAGE}`]: json(view({ plan: '4d' })),
      [`GET ${MANAGE}/availability`]: json({
        days: days().map((d) => ({ ...d, available: true, windows })),
      }),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    fireEvent.click(
      await screen.findByRole('button', { name: /Monday, December 7$/ }),
    );
    click('Delivery Mon Dec 7, 5–7 pm');
    const picks = within(
      await screen.findByRole('group', { name: 'Collection day' }),
    );
    expect(
      picks.getByRole('button', { name: /Friday, December 11$/ }),
    ).toBeTruthy();
    expect(
      picks.queryByRole('button', { name: /Saturday, December 12$/ }),
    ).toBeNull();
  });

  it('asks availability with the booking packs, lets own days be picked, and moves', async () => {
    let moved = false;
    const s = stub({
      [`GET ${MANAGE}`]: () =>
        json(
          moved
            ? view({
                dropoffDate: '2026-12-05',
                dropoffWindow: 'sat-am',
                dropoffWindowLabel: 'Sat 8–11 AM',
                pickupDate: '2026-12-12',
                pickupWindow: 'sat-pm',
                pickupWindowLabel: 'Sat 1–4 PM',
                reschedulesLeft: 1,
              })
            : view(),
        ),
      [`GET ${MANAGE}/availability`]: () => json({ days: days() }),
      [`POST ${MANAGE}/reschedule`]: () => {
        moved = true;
        return json(view());
      },
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    const own = await screen.findByRole('button', {
      name: /Saturday, December 12$/,
    });
    expect((own as HTMLButtonElement).disabled).toBe(false);
    const av = s.calls.find((c) => c.url.startsWith(`${MANAGE}/availability`))!;
    const q = new URLSearchParams(av.url.split('?')[1]);
    // the booking's add-on packs, sent as they are (not worked out from the kit items)
    expect(q.get('bigTotes')).toBe('1');
    expect(q.get('smallTotes')).toBe('0');
    expect(q.get('dollies')).toBe('0');
    expect(q.get('selfPickup')).toBeNull();
    // a day the booking does not hold, and that is booked, stays disabled
    const move = screen.getByRole('button', { name: 'Move my booking' });
    expect((move as HTMLButtonElement).disabled).toBe(true);
    cleanup();

    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    await waitFor(() =>
      expect(
        screen.getByText('Done. Your booking has moved to the new dates.'),
      ).toBeTruthy(),
    );
    const post = s.calls.find((c) => c.method === 'POST')!;
    expect(post.body).toEqual({
      dropoffDate: '2026-12-05',
      dropoffWindow: 'sat-am',
      pickupDate: '2026-12-12',
      pickupWindow: 'sat-pm',
    });
    // refreshed from GET after the move
    await screen.findByText('Sat Dec 5, 8–11 AM');
    expect(screen.getByText(/You can change dates 1 more time,/)).toBeTruthy();
  });

  it.each(['sold_out', 'window_full', 'date_blocked'])(
    'refreshes after %s without discarding still-valid choices',
    async (code) => {
      const s = stub(routes(() => json({ error: code }, 409)));
      open();
      await screen.findByText('Hi Dana');
      await pickNewDates();
      click('Move my booking');
      expect((await screen.findByRole('alert')).textContent).toContain(
        'Availability changed.',
      );
      const preserved = await screen.findByRole('button', {
        name: 'Collection Sat Dec 12, 1–4 PM',
        pressed: true,
      });
      expect(preserved).toBeTruthy();
      expect(
        s.calls.filter((c) => c.url.startsWith(`${MANAGE}/availability`)),
      ).toHaveLength(2);
      expect(
        (
          screen.getByRole('button', {
            name: 'Move my booking',
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(false);
    },
  );

  it('keeps the delivery and selected collection date if only the collection window fills', async () => {
    let filled = false;
    const s = stub({
      ...routes(() => {
        if (filled) return json(view());
        filled = true;
        return json({ error: 'window_full' }, 409);
      }),
      [`GET ${MANAGE}/availability`]: () =>
        json({
          days: days().map((d) =>
            filled && d.date === '2026-12-12'
              ? {
                  ...d,
                  windows: d.windows.map((w) =>
                    w.id === 'sat-pm'
                      ? { ...w, available: false, reason: 'full' }
                      : w,
                  ),
                }
              : d,
          ),
        }),
    });
    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    click('Move my booking');
    const full = await screen.findByRole('button', {
      name: 'Collection Sat Dec 12, 1–4 PM — Full',
    });
    expect((full as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText('Delivery Sat Dec 5 · 8–11 AM')).toBeTruthy();
    expect(
      screen.getByRole('button', {
        name: /Saturday, December 12$/,
        pressed: true,
      }),
    ).toBeTruthy();
    expect(
      (
        screen.getByRole('button', {
          name: 'Move my booking',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    click('Collection Sat Dec 12, 8–11 AM');
    click('Move my booking');
    await screen.findByText('Done. Your booking has moved to the new dates.');
    expect(
      s.calls.filter((c) => c.method === 'POST').at(-1)?.body,
    ).toMatchObject({
      dropoffDate: '2026-12-05',
      dropoffWindow: 'sat-am',
      pickupDate: '2026-12-12',
      pickupWindow: 'sat-am',
    });
  });

  it.each([
    ['too_late', /less than 72 hours before your delivery/],
    ['too_many_changes', /used all your free date changes/],
  ])('shows %s and leaves the picker', async (code, re) => {
    stub(routes(() => json({ error: code }, 409)));
    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toMatch(re);
    expect(screen.queryByRole('heading', { name: 'Change dates' })).toBeNull();
  });

  it('shows 429 for a reschedule', async () => {
    stub(routes(() => json({ error: 'too_many_attempts' }, 429)));
    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    expect(
      await screen.findByText('Too many tries. Wait a few minutes.'),
    ).toBeTruthy();
  });

  it('uses the handoff availability for self-pickup', async () => {
    const s = stub({
      [`GET ${MANAGE}`]: json(
        view({
          selfPickup: true,
          handoff: { label: 'Amelia hub', address: 'x', instructions: '' },
        }),
      ),
      // Handoff windows, with the normal schedule alongside for the collection day.
      [`GET ${MANAGE}/availability`]: () =>
        json({
          days: days().map((d) => ({
            ...d,
            windows: d.windows.length
              ? [{ id: 'pickup-sat-am', label: 'Sat 9–10 AM' }]
              : [],
            deliveryWindows: d.windows,
          })),
        }),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    await screen.findByRole('button', { name: /Saturday, December 5$/ });
    const av = s.calls.filter((c) =>
      c.url.startsWith(`${MANAGE}/availability`),
    );
    expect(av).toHaveLength(1);
    expect(av[0].url).toContain('selfPickup=true');
    fireEvent.click(
      screen.getByRole('button', { name: /Saturday, December 5$/ }),
    );
    expect(
      screen.getByRole('button', { name: 'Pick-up Sat Dec 5, 9–10 AM' }),
    ).toBeTruthy();
    expect(screen.getByText('Pick-up at Amelia hub')).toBeTruthy();
  });
});

describe('held days and add-ons', () => {
  it('sends the booking add-ons and opens every held day to the booking', async () => {
    const s = stub({
      [`GET ${MANAGE}`]: json(
        view({
          addOns: { bigTotes: 2, smallTotes: 3, dollies: 1 },
          heldDays: ['2026-12-26'],
        }),
      ),
      [`GET ${MANAGE}/availability`]: () =>
        json({
          days: days().map((d) =>
            d.date === '2026-12-05'
              ? { ...d, available: false, fits: false, pickupFits: false }
              : d,
          ),
        }),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    const held = await screen.findByRole('button', {
      name: /Saturday, December 26$/,
    });
    expect((held as HTMLButtonElement).disabled).toBe(false);
    // booked and not one of the booking's own days: stays disabled
    const booked = screen.getByRole('button', {
      name: /Saturday, December 5\s*sold out/i,
    });
    expect((booked as HTMLButtonElement).disabled).toBe(true);
    const av = s.calls.find((c) => c.url.startsWith(`${MANAGE}/availability`))!;
    const q = new URLSearchParams(av.url.split('?')[1]);
    expect([q.get('bigTotes'), q.get('smallTotes'), q.get('dollies')]).toEqual([
      '2',
      '3',
      '1',
    ]);
  });
});

describe('cancel', () => {
  const cancelled = view({
    status: 'cancelled',
    canCancel: false,
    canReschedule: false,
  });

  it('previews a full refund at 72 hours or more, then cancels and refreshes', async () => {
    let done = false;
    const s = stub({
      [`GET ${MANAGE}`]: () => json(done ? cancelled : view()),
      [`POST ${MANAGE}/cancel`]: () => {
        done = true;
        return json({
          status: 'cancelled',
          refundCents: 2500,
          message:
            'Your $25 deposit is being refunded to your card (5–10 business days).',
        });
      },
    });
    open();
    await screen.findByText('Hi Dana');
    click('Cancel booking');
    expect(
      await screen.findByText(
        /Your \$25\.00 deposit is refunded in full if you cancel now\. Refunds go back to your original card within 5–10 business days\./,
      ),
    ).toBeTruthy();
    click('Yes, cancel my booking');
    await screen.findByText(
      'Your $25 deposit is being refunded to your card (5–10 business days).',
    );
    const post = s.calls.find((c) => c.method === 'POST')!;
    expect(post.body).toEqual({ confirm: true });
    await screen.findByText('Cancelled');
    expect(screen.queryByRole('button', { name: 'Cancel booking' })).toBeNull();
  });

  it('previews the kept deposit inside 72 hours, with contact wording', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        view({ cancelRefundCents: 0, canReschedule: false }),
      ),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Cancel booking');
    await screen.findByText(/less than 72 hours away/);
    expect(
      screen.getByText(/so the \$25\.00 deposit is non-refundable/),
    ).toBeTruthy();
    expect(
      screen.getByText(/Contact us if something unexpected has happened\./),
    ).toBeTruthy();
    expect(
      screen.queryByRole('button', { name: 'Change dates instead' }),
    ).toBeNull();
  });

  it.each(['pending_review', 'awaiting_payment'] as const)(
    'says nothing was charged before and during cancellation for %s',
    async (status) => {
      stub({
        [`GET ${MANAGE}`]: json(
          view({
            status,
            depositPaid: false,
            paidCents: 0,
            balanceStatus: '',
            cancelRefundCents: 0,
            cancelDeadline: '2026-12-09T09:00:00-05:00',
            canReschedule: status === 'awaiting_payment',
          }),
        ),
      });
      open();
      await screen.findByText('Hi Dana');
      const actions = screen.getByRole('region', {
        name: 'Need to change something?',
      });
      expect(
        within(actions).getByText('Nothing has been charged.'),
      ).toBeTruthy();
      expect(
        within(actions).queryByText(
          /refund|deposit is kept|your deposit moves/i,
        ),
      ).toBeNull();
      expect(within(actions).queryByText(/Free cancellation ends/)).toBeNull();
      if (status === 'awaiting_payment')
        expect(
          within(actions).getByRole('button', { name: 'Change dates' }),
        ).toBeTruthy();
      click('Cancel booking');
      expect(await screen.findByText('Nothing has been charged.')).toBeTruthy();
    },
  );

  it('keeps the booking when the customer backs out, and shows a payments error', async () => {
    stub({
      [`GET ${MANAGE}`]: json(view()),
      [`POST ${MANAGE}/cancel`]: json({ error: 'payments_unavailable' }, 503),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Cancel booking');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Keep my booking' }),
    );
    expect(screen.getByRole('button', { name: 'Cancel booking' })).toBeTruthy();
    click('Cancel booking');
    fireEvent.click(
      await screen.findByRole('button', { name: 'Yes, cancel my booking' }),
    );
    expect(
      await screen.findByText("We can't process that right now. Text us."),
    ).toBeTruthy();
    expect(
      screen.getByRole('button', { name: 'Yes, cancel my booking' }),
    ).toBeTruthy();
  });
});

describe('failed actions keep the page usable', () => {
  it.each([
    [409, 'too_late', "We couldn't cancel right now"],
    [429, 'too_many_attempts', 'Too many tries. Wait a few minutes.'],
    [500, '', "We couldn't cancel right now"],
  ])(
    'cancel %i shows an alert and keeps the confirm button',
    async (status, code, msg) => {
      stub({
        [`GET ${MANAGE}`]: json(view()),
        [`POST ${MANAGE}/cancel`]: json({ error: code }, status),
      });
      open();
      await screen.findByText('Hi Dana');
      click('Cancel booking');
      fireEvent.click(
        await screen.findByRole('button', { name: 'Yes, cancel my booking' }),
      );
      expect((await screen.findByRole('alert')).textContent).toContain(msg);
      expect(
        screen.getByRole('button', { name: 'Yes, cancel my booking' }),
      ).toBeTruthy();
    },
  );

  it('a 500 on reschedule shows an alert and keeps the picker', async () => {
    stub({
      [`GET ${MANAGE}`]: json(view()),
      [`GET ${MANAGE}/availability`]: () => json({ days: days() }),
      [`POST ${MANAGE}/reschedule`]: json({ error: '' }, 500),
    });
    open();
    await screen.findByText('Hi Dana');
    await pickNewDates();
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    expect((await screen.findByRole('alert')).textContent).toContain(
      "We couldn't move your booking right now",
    );
    expect(
      screen.getByRole('button', { name: 'Move my booking' }),
    ).toBeTruthy();
  });

  it('moves a self-return booking with just the return day', async () => {
    const s = stub({
      [`GET ${MANAGE}`]: json(
        view({ selfReturn: true, pickupLabel: undefined }),
      ),
      [`GET ${MANAGE}/availability`]: () => json({ days: days() }),
      [`POST ${MANAGE}/reschedule`]: json(view({ selfReturn: true })),
    });
    open();
    await screen.findByText('Hi Dana');
    click('Change dates');
    fireEvent.click(
      await screen.findByRole('button', { name: /Saturday, December 5$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Delivery Sat Dec 5, 8–11 AM' }),
    );
    fireEvent.click(
      await screen.findByRole('button', { name: /Saturday, December 12$/ }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    await screen.findByText('Done. Your booking has moved to the new dates.');
    expect(s.calls.find((c) => c.method === 'POST')!.body).toEqual({
      dropoffDate: '2026-12-05',
      dropoffWindow: 'sat-am',
      pickupDate: '2026-12-12',
      pickupWindow: 'return-1000',
    });
  });
});

describe('analytics', () => {
  it('sends no events from the manage page and never the token', async () => {
    const s = stub({ [`GET ${MANAGE}`]: json(view()) });
    open('&utm_source=x');
    await screen.findByText('Hi Dana');
    track('page_view');
    await waitFor(() => expect(s.events.length).toBe(1));
    expect(s.events.join(' ')).not.toContain(TOKEN);
    expect(s.events).toEqual([JSON.stringify({ name: 'page_view' })]);
  });

  it('fires no automatic funnel event on the manage page', async () => {
    const s = stub({ [`GET ${MANAGE}`]: json(view()) });
    open();
    await screen.findByText('Hi Dana');
    expect(s.events).toEqual([]);
  });
});

describe('party rentals', () => {
  const partyView = (over: Partial<ManageBooking> = {}): ManageBooking =>
    view({
      product: 'party',
      plan: 'party-weekend',
      partyDate: '2026-12-12',
      dropoffDate: '2026-12-11',
      dropoffWindow: 'wkd-1700',
      dropoffWindowLabel: '5–7 pm',
      pickupDate: '2026-12-13',
      pickupWindow: 'wke-1400',
      pickupWindowLabel: '2–4 pm',
      packs: { bigTotes: 0, smallTotes: 0, dollies: 0 },
      addOns: { bigTotes: 0, smallTotes: 0, dollies: 0 },
      items: { chairs: 24, tables6: 4, coolers: 1 },
      dropoffLabel: '125 Main St, Batavia, OH',
      pickupLabel: '125 Main St, Batavia, OH',
      cancelFreeHours: 48,
      cancelPolicyText:
        'Cancel 48+ hours before delivery for a full $25 refund. Inside 48 hours the deposit is kept.',
      ...over,
    });

  const partyDays = (): AvailabilityDay[] => [
    {
      date: '2026-12-18',
      windows: [{ id: 'wkd-1700', label: '5–7 pm', available: true }],
      available: true,
      fits: true,
      pickupFits: true,
      blocked: false,
    },
    {
      date: '2026-12-19',
      windows: [{ id: 'wke-0800', label: '8–10 am', available: true }],
      available: true,
      fits: true,
      pickupFits: true,
      blocked: false,
    },
    {
      date: '2026-12-20',
      windows: [{ id: 'wke-1400', label: '2–4 pm', available: true }],
      available: true,
      fits: true,
      pickupFits: true,
      blocked: false,
    },
    {
      date: '2026-12-21',
      returnWindows: [
        { id: 'return-1800', label: '6–6:30 pm', available: true },
      ],
      windows: [{ id: 'wkd-1700', label: '5–7 pm', available: true }],
      available: true,
      fits: true,
      pickupFits: true,
      blocked: false,
    },
  ];

  it('shows party items, party date, party address at each handoff and 48-hour policy', async () => {
    stub({ [`GET ${MANAGE}`]: json(partyView({ pickupLabel: undefined })) });
    open();
    await screen.findByText('Your party rental');
    expect(screen.getByText('24 chairs, 4 6 ft tables, 1 cooler')).toBeTruthy();
    for (const label of ['Delivery', 'Collection']) {
      const row = screen.getByText(label, {
        selector: 'dt',
      }).nextElementSibling!;
      expect(row.textContent).toContain('125 Main St, Batavia, OH');
    }
    expect(screen.queryByText('Collection address')).toBeNull();
    expect(screen.getByText(/Cancel 48\+ hours before delivery/)).toBeTruthy();
  });

  it('reschedules a party booking using party availability and sends partyDate', async () => {
    const s = stub({
      [`GET ${MANAGE}`]: json(partyView()),
      [`GET ${MANAGE}/availability`]: () => json({ days: partyDays() }),
      [`POST ${MANAGE}/reschedule`]: json(
        partyView({
          partyDate: '2026-12-19',
          dropoffDate: '2026-12-18',
          pickupDate: '2026-12-21',
        }),
      ),
    });
    open();
    await screen.findByText('Your party rental');
    click('Change dates');
    expect(
      await screen.findByText(
        /Party rentals are for Friday, Saturday or Sunday/,
      ),
    ).toBeTruthy();
    fireEvent.click(
      await screen.findByRole('button', { name: /Saturday, December 19$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Delivery Fri Dec 18, 5–7 pm' }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Collection Mon Dec 21, 5–7 pm' }),
    );
    fireEvent.click(screen.getByRole('button', { name: 'Move my booking' }));
    await screen.findByText('Done. Your booking has moved to the new dates.');

    const availCall = s.calls.find((c) => c.url.includes('/availability'))!;
    expect(availCall.url).toContain('product=party');
    expect(availCall.url).toContain('chairs=24');
    expect(availCall.url).toContain('tables6=4');
    expect(s.calls.find((c) => c.method === 'POST')!.body).toEqual({
      partyDate: '2026-12-19',
      dropoffDate: '2026-12-18',
      dropoffWindow: 'wkd-1700',
      pickupDate: '2026-12-21',
      pickupWindow: 'wkd-1700',
    });
  });

  it('shows the return window in the reschedule summary for self-pickup party bookings', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        partyView({
          selfPickup: true,
          selfReturn: true,
          dropoffLabel: undefined,
          handoff: {
            label: 'Batavia handoff spot',
            address: '10 Depot Rd, Batavia, OH',
            instructions: 'Text when arriving.',
          },
        }),
      ),
      [`GET ${MANAGE}/availability`]: () => json({ days: partyDays() }),
    });
    open();
    await screen.findByText('Your party rental');
    click('Change dates');
    fireEvent.click(
      await screen.findByRole('button', { name: /Saturday, December 19$/ }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Pick-up Fri Dec 18, 5–7 pm' }),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Return Mon Dec 21, 6–6:30 pm' }),
    );
    expect(
      screen.getByText(
        /Pick-up Fri Dec 18, 5–7 pm · Return Mon Dec 21, 6–6:30 pm/,
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/Return by Mon Dec 21/)).toBeNull();
  });

  it('shows On hold pending review and hides payment prompts on an unsettled short delivery', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        partyView({
          status: 'delivered',
          balanceStatus: 'held',
          balanceCents: 0,
          dueLaterCents: 0,
          canPayBalance: false,
          canReschedule: false,
          canCancel: false,
        }),
      ),
    });
    open();
    await screen.findByText('Your party rental');
    expect(screen.getByText('On hold pending review')).toBeTruthy();
    expect(screen.getByText(/remaining balance is on hold/)).toBeTruthy();
    expect(screen.queryByText(/We normally charge/)).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
    expect(screen.queryByRole('button', { name: /Pay balance/ })).toBeNull();
  });

  it('shows Nothing due and no booking actions after a short-delivery party balance has been settled', async () => {
    stub({
      [`GET ${MANAGE}`]: json(
        partyView({
          status: 'delivered',
          balanceStatus: 'none',
          balanceCents: 0,
          dueLaterCents: 0,
          canReschedule: false,
          canCancel: false,
        }),
      ),
    });
    open();
    await screen.findByText('Your party rental');
    expect(screen.getByText('Nothing due.')).toBeTruthy();
    expect(screen.queryByText(/We normally charge/)).toBeNull();
    expect(screen.queryByRole('button', { name: 'Change dates' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Cancel booking' })).toBeNull();
  });
});
