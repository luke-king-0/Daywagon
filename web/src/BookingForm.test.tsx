import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import { useState } from 'preact/hooks';
import { DatePicker, useDateSelection } from './DatePicker';
import {
  BookingForm,
  BookingSubmit,
  EMPTY_DRAFT,
  IDLE_SUBMIT,
  validate,
} from './BookingForm';
import { resetTracking, type Quote } from './api';
import { TERMS_VERSION } from './pricing';
import { resetSource } from './source';
import { clearSubmission } from './submission';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

const ADD_ONS = { bigTotes: 1, smallTotes: 0, dollies: 0 };
const QUOTE: Quote = {
  lines: [],
  trips: [],
  subtotalCents: 15700,
  taxCents: 0,
  totalCents: 15700,
  depositCents: 2500,
  dueLaterCents: 13200,
  needsReview: false,
  pricingVersion: 'v1',
};

// Dec 3 to Dec 27; only Saturdays have windows.
const DAYS = Array.from({ length: 25 }, (_, i) => {
  const date = `2026-12-${String(3 + i).padStart(2, '0')}`;
  const sat = new Date(`${date}T12:00:00Z`).getUTCDay() === 6;
  return {
    date,
    windows: sat
      ? [
          { id: 'sat-am', label: 'Sat 8–11 AM' },
          { id: 'sat-pm', label: 'Sat 1–4 PM' },
        ]
      : [],
    available: sat,
    fits: true,
    pickupFits: true,
  };
});

function stub(
  booking: () => Response | Promise<Response> = () =>
    json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 201),
) {
  const f = vi.fn((url: string, init?: RequestInit) => {
    if (url.startsWith('/api/availability'))
      return Promise.resolve(json({ days: DAYS }));
    if (url.startsWith('/api/holds/') && init?.method === 'DELETE')
      return Promise.resolve(new Response(null, { status: 204 }));
    if (url === '/api/holds')
      return Promise.resolve(
        json({ holdId: 'h1', expiresAt: '2026-12-01T15:42:00Z' }, 201),
      );
    if (url === '/api/bookings') return Promise.resolve(booking());
    if (url === '/api/events')
      return Promise.resolve(new Response(null, { status: 204 }));
    return Promise.reject(new Error(`unexpected ${url}`));
  });
  vi.stubGlobal('fetch', f);
  return f;
}

const bookingBodies = (f: ReturnType<typeof stub>) =>
  f.mock.calls
    .filter(([u]) => u === '/api/bookings')
    .map(([, init]) => JSON.parse(init!.body as string));
const releaseCalls = (f: ReturnType<typeof stub>) =>
  f.mock.calls.filter(([, init]) => init?.method === 'DELETE');

const assign = vi.fn();
const UUID_V4 =
  /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

// The quote page's steps 2 and 3 in miniature: the date selection with its hold button, then, once the dates are
// held, the booking form with its pay button outside the form, as in the sticky bar.
function Flow(props: {
  quote: Quote;
  selfReturn: boolean;
  termsVersion: string;
  isCurrentStep?: () => boolean;
}) {
  const sel = useDateSelection({
    plan: '1w',
    planDays: 7,
    selfReturn: props.selfReturn,
    addOns: ADD_ONS,
    active: true,
    resetKey: '',
  });
  const [state, setState] = useState(IDLE_SUBMIT);
  const [draft, setDraft] = useState(EMPTY_DRAFT);
  const d = sel.drop;
  const p = sel.pick;
  return (
    <>
      {sel.hold && d && p ? (
        <>
          <BookingForm
            formId="booking-form"
            draft={draft}
            onDraft={setDraft}
            onSubmitState={setState}
            request={{
              holdId: sel.hold.id,
              plan: '1w',
              selfReturn: props.selfReturn,
              addOns: ADD_ONS,
              dropoff: { placeId: 'd1' },
              ...(props.selfReturn ? {} : { pickup: { placeId: 'p1' } }),
              dropoffDate: d.date,
              dropoffWindow: d.windowId,
              pickupDate: p.date,
              pickupWindow: p.windowId,
            }}
            summary={sel.summary}
            quote={props.quote}
            depositCents={2500}
            termsVersion={props.termsVersion}
            onRedirect={sel.keepForCheckout}
            onHoldLost={sel.holdLost}
            isCurrentStep={props.isCurrentStep}
          />
          <BookingSubmit
            formId="booking-form"
            quote={props.quote}
            state={state}
          />
        </>
      ) : (
        <>
          <DatePicker sel={sel} />
          <button
            type="button"
            disabled={!sel.canHold}
            onClick={() => void sel.submit()}
          >
            Hold these dates
          </button>
        </>
      )}
    </>
  );
}

async function openForm(
  over: {
    quote?: Quote;
    selfReturn?: boolean;
    termsVersion?: string;
    isCurrentStep?: () => boolean;
  } = {},
) {
  const view = render(
    <Flow
      quote={over.quote ?? QUOTE}
      selfReturn={over.selfReturn ?? false}
      termsVersion={over.termsVersion ?? TERMS_VERSION}
      isCurrentStep={over.isCurrentStep}
    />,
  );
  fireEvent.click(
    await screen.findByRole('button', { name: /Saturday, December 5$/ }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: 'Delivery Sat Dec 5, 8–11 AM' }),
  );
  fireEvent.click(
    screen.getByRole('button', { name: /Saturday, December 12$/ }),
  );
  if (!over.selfReturn)
    fireEvent.click(
      screen.getByRole('button', { name: 'Collection Sat Dec 12, 1–4 PM' }),
    );
  fireEvent.click(screen.getByRole('button', { name: 'Hold these dates' }));
  await screen.findByRole('form', { name: 'Booking details' });
  return view;
}

const type = (label: string | RegExp, value: string) =>
  fireEvent.input(screen.getByLabelText(label), { target: { value } });
function fill() {
  type('Full name', ' Pat Lee ');
  type('Mobile phone', '(513) 555-0142');
  type('Email', 'pat@example.com');
  agree();
}
const agree = () => fireEvent.click(screen.getByLabelText(AGREE));
const AGREE = 'I agree to the rental terms';
const payButton = () =>
  screen.getByRole('button', { name: /Pay \$25 deposit/ });
const pay = () => fireEvent.click(payButton());

// The stubbed hold expires at 15:42Z, so pin the clock before it.
function pinClock() {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-12-01T15:12:00Z'));
}

afterEach(async () => {
  cleanup();
  resetTracking();
  resetSource();
  sessionStorage.clear();
  clearSubmission();
  vi.useRealTimers();
  // unmount releases run on a later tick; let them land on this test's stub, not the next one's
  await new Promise((r) => setTimeout(r, 50));
  assign.mockReset();
  vi.unstubAllGlobals();
});

function stubLocation() {
  vi.stubGlobal('location', { ...window.location, assign });
}

describe('validate', () => {
  const ok = { name: 'Pat', phone: '5135550142', email: 'a@b.co', notes: '' };
  it('accepts a good contact, a leading 1 and formatting', () => {
    expect(validate(ok)).toEqual({});
    expect(validate({ ...ok, phone: '+1 (513) 555-0142' })).toEqual({});
  });
  it('rejects each bad field', () => {
    expect(validate({ ...ok, name: '  ' }).name).toBeTruthy();
    expect(validate({ ...ok, name: 'x'.repeat(81) }).name).toBeTruthy();
    expect(validate({ ...ok, phone: '555-0142' }).phone).toBeTruthy();
    expect(validate({ ...ok, phone: '25135550142' }).phone).toBeTruthy();
    expect(validate({ ...ok, email: 'pat@example' }).email).toBeTruthy();
    expect(validate({ ...ok, email: 'pat example@x.com' }).email).toBeTruthy();
    expect(validate({ ...ok, notes: 'x'.repeat(501) }).notes).toBeTruthy();
    expect(validate({ ...ok, notes: 'x'.repeat(500) })).toEqual({});
  });
});

describe('booking form', () => {
  it('shows labelled fields, a summary and who handles checkout', async () => {
    stub();
    await openForm();
    expect(
      screen.getByLabelText('Full name').getAttribute('autocomplete'),
    ).toBe('name');
    expect(
      screen.getByLabelText('Mobile phone').getAttribute('autocomplete'),
    ).toBe('tel');
    expect(screen.getByLabelText('Email').getAttribute('autocomplete')).toBe(
      'email',
    );
    expect(screen.getByLabelText(/Notes/)).toBeTruthy();
    expect(
      screen.getAllByText(
        /Delivery Sat Dec 5, 8–11 AM · Collection Sat Dec 12, 1–4 PM/,
      ).length,
    ).toBeGreaterThan(0);
    expect(screen.getByText('$157.00')).toBeTruthy();
    expect(screen.getByText('$25.00')).toBeTruthy();
    expect(screen.getByText('Stripe handles checkout.')).toBeTruthy();
  });

  it('shows the balance and when it is charged on the pay step', async () => {
    stub();
    await openForm();
    expect(
      screen.getByText(
        '$132.00, normally charged to this card within one business day after we deliver',
      ),
    ).toBeTruthy();
  });

  it('says pick-up day, never delivery, for a self-pickup quote', async () => {
    stub();
    await openForm({
      quote: {
        ...QUOTE,
        lines: [
          {
            code: 'self_pickup',
            label: 'Self pick-up',
            amountCents: -1000,
            why: '',
          },
        ],
      },
    });
    expect(
      screen.getByText(
        '$132.00, normally charged to this card within one business day after you pick up your equipment',
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/charged to this card on delivery/)).toBeNull();
  });

  it('shows inline errors and does not post an invalid form', async () => {
    const f = stub();
    await openForm();
    pay();
    expect(screen.getByText('Enter your name.')).toBeTruthy();
    expect(screen.getByText('Enter a 10-digit US phone number.')).toBeTruthy();
    expect(screen.getByText('Enter a valid email address.')).toBeTruthy();
    expect(
      screen.getByLabelText('Full name').getAttribute('aria-invalid'),
    ).toBe('true');
    expect(bookingBodies(f)).toHaveLength(0);
  });

  it('moves focus to the first invalid field, then to the terms box once the fields are valid', async () => {
    stub();
    await openForm();
    pay();
    expect(document.activeElement).toBe(screen.getByLabelText('Full name'));
    fireEvent.input(screen.getByLabelText('Full name'), {
      target: { value: 'Ada Lovelace' },
    });
    pay();
    expect(document.activeElement).toBe(screen.getByLabelText('Mobile phone'));
    fireEvent.input(screen.getByLabelText('Mobile phone'), {
      target: { value: '5135550100' },
    });
    fireEvent.input(screen.getByLabelText('Email'), {
      target: { value: 'ada@example.com' },
    });
    pay();
    expect(document.activeElement).toBe(
      screen.getByRole('checkbox', { name: /rental terms/ }),
    );
  });

  it('links the terms in a new tab and blocks Pay until the box is ticked', async () => {
    const f = stub();
    await openForm();
    const link = screen.getByRole('link', { name: 'rental terms' });
    expect(link.getAttribute('href')).toBe(
      `/?page=terms&version=${TERMS_VERSION}`,
    );
    expect(link.getAttribute('target')).toBe('_blank');
    type('Full name', 'Pat Lee');
    type('Mobile phone', '(513) 555-0142');
    type('Email', 'pat@example.com');
    pay();
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Tick the box to agree to the rental terms.',
    );
    expect(screen.getByLabelText(AGREE).getAttribute('aria-invalid')).toBe(
      'true',
    );
    expect(bookingBodies(f)).toHaveLength(0);
    agree();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('blocks checkout when pricing requires a different terms document', async () => {
    const f = stub();
    await openForm({ termsVersion: 'next-version' });
    fill();
    expect(screen.getByRole('alert').textContent).toContain('Reload this page');
    expect((screen.getByLabelText(AGREE) as HTMLInputElement).disabled).toBe(
      true,
    );
    pay();
    expect(bookingBodies(f)).toHaveLength(0);
  });

  it('on 409 terms_changed clears consent and blocks retries until reload', async () => {
    stubLocation();
    const f = stub(() => json({ error: 'terms_changed' }, 409));
    await openForm();
    fill();
    pay();
    expect((await screen.findByRole('alert')).textContent).toBe(
      'Our rental terms have changed. Reload this page and review the current terms before booking.',
    );
    expect((screen.getByLabelText(AGREE) as HTMLInputElement).checked).toBe(
      false,
    );
    expect(assign).not.toHaveBeenCalled();
    agree();
    pay();
    expect(bookingBodies(f)).toHaveLength(1);
    expect(assign).not.toHaveBeenCalled();
  });

  it('posts the booking with place ids and dates, then redirects without releasing the hold', async () => {
    stubLocation();
    pinClock();
    const f = stub();
    const { unmount } = await openForm();
    fill();
    type(/Notes/, 'Gate code 42');
    pay();
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    expect(bookingBodies(f)).toEqual([
      {
        submissionId: expect.stringMatching(UUID_V4),
        holdId: 'h1',
        plan: '1w',
        selfReturn: false,
        addOns: ADD_ONS,
        dropoff: { placeId: 'd1' },
        pickup: { placeId: 'p1' },
        contact: {
          name: 'Pat Lee',
          phone: '(513) 555-0142',
          email: 'pat@example.com',
        },
        notes: 'Gate code 42',
        dropoffDate: '2026-12-05',
        dropoffWindow: 'sat-am',
        pickupDate: '2026-12-12',
        pickupWindow: 'sat-pm',
        agreedTerms: true,
        termsVersion: TERMS_VERSION,
      },
    ]);
    // the picker going away during navigation must not give the stock back
    unmount();
    await new Promise((r) => setTimeout(r, 50));
    expect(releaseCalls(f)).toHaveLength(0);
  });

  it('has a honeypot that is out of the tab order and hidden from assistive tech', async () => {
    stub();
    await openForm();
    const input = screen.getByLabelText('Leave this empty');
    expect(input.getAttribute('name')).toBe('rb_extra');
    expect(input.getAttribute('tabindex')).toBe('-1');
    expect(input.getAttribute('autocomplete')).toBe('off');
    expect(input.closest('[aria-hidden="true"]')).toBeTruthy();
  });

  it('sends the honeypot only when something is typed in it', async () => {
    stubLocation();
    pinClock();
    const f = stub();
    await openForm();
    fill();
    type('Leave this empty', 'spam.example');
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(1));
    expect(bookingBodies(f)[0].website).toBe('spam.example');
  });

  it('omits pickup and notes on self-return', async () => {
    stubLocation();
    const f = stub();
    await openForm({ selfReturn: true });
    fill();
    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    const body = bookingBodies(f)[0];
    expect(body.pickup).toBeUndefined();
    expect(body.notes).toBeUndefined();
    expect(body.selfReturn).toBe(true);
  });

  it('reads "Save card, we\'ll confirm" for a review quote', async () => {
    stub();
    await openForm({ quote: { ...QUOTE, needsReview: true } });
    expect(
      screen.getByRole('button', { name: "Save card, we'll confirm" }),
    ).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Pay \$25/ })).toBeNull();
  });

  const failWith = (status: number, error: string) => () =>
    json({ error }, status);

  it.each([
    [409, 'hold_expired', 'Your hold ran out. Pick your dates again.'],
    [409, 'hold_mismatch', 'Your selection changed. Pick your dates again.'],
    [
      409,
      'date_blocked',
      'Those dates are no longer available. Pick another day.',
    ],
  ])(
    'on %i %s sends the customer back to pick dates',
    async (status, code, text) => {
      const f = stub(failWith(status, code));
      await openForm();
      fill();
      pay();
      expect((await screen.findAllByText(text)).length).toBeGreaterThan(0);
      expect(screen.queryByLabelText('Full name')).toBeNull();
      expect(
        screen.getByRole('button', { name: 'Hold these dates' }),
      ).toBeTruthy();
      await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
    },
  );

  it.each([
    [
      400,
      'invalid_contact',
      'Check your name, phone and email, then try again.',
    ],
    [503, 'payments_unavailable', 'Online booking opens soon.'],
    [502, 'payments_unavailable', 'Online booking opens soon.'],
    [500, '', "We couldn't start checkout. Try again in a moment."],
    [
      503,
      'hold_unavailable',
      "We couldn't start checkout. Try again in a moment.",
    ],
    [
      503,
      'booking_unavailable',
      "We couldn't start checkout. Try again in a moment.",
    ],
    [
      400,
      'invalid_location',
      "We couldn't start checkout. Try again in a moment.",
    ],
  ])(
    'on %i %s shows a message and lets the customer retry',
    async (status, code, text) => {
      stubLocation();
      stub(failWith(status, code));
      await openForm();
      fill();
      pay();
      expect((await screen.findByRole('alert')).textContent).toBe(text);
      expect(assign).not.toHaveBeenCalled();
      // the bar's button follows the form's state a render later
      await waitFor(() =>
        expect(
          screen
            .getByRole('button', { name: /Pay \$25 deposit/ })
            .hasAttribute('disabled'),
        ).toBe(false),
      );
    },
  );

  it('shows the retry message and re-enables the button when the network fails', async () => {
    stubLocation();
    stub(() => Promise.reject(new TypeError('Failed to fetch')));
    await openForm();
    fill();
    pay();
    expect((await screen.findByRole('alert')).textContent).toBe(
      "We couldn't start checkout. Try again in a moment.",
    );
    expect(assign).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(
        screen
          .getByRole('button', { name: /Pay \$25 deposit/ })
          .hasAttribute('disabled'),
      ).toBe(false),
    );
  });

  it('keeps one submission id across retries of the same request, and starts a new one when it changes', async () => {
    stubLocation();
    let fail = true;
    const f = stub(() =>
      fail
        ? json({ error: 'payments_unavailable' }, 502)
        : json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 200),
    );
    await openForm();
    fill();
    pay();
    await screen.findByRole('alert');
    // The same request again: the lost-answer retry keeps its id.
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    const [a, b] = bookingBodies(f);
    expect(a.submissionId).toMatch(UUID_V4);
    expect(b.submissionId).toBe(a.submissionId);
    // A changed request is a new attempt.
    type(/Mobile phone/, '(513) 555-0199');
    fail = false;
    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    const sent = bookingBodies(f);
    expect(sent).toHaveLength(3);
    expect(sent[2].submissionId).toMatch(UUID_V4);
    expect(sent[2].submissionId).not.toBe(a.submissionId);
  });

  it('keeps only the id and a digest in sessionStorage, never the contact', async () => {
    stubLocation();
    stub(() => json({ error: 'payments_unavailable' }, 502));
    await openForm();
    fill();
    type(/Notes/, 'Gate code 4417');
    pay();
    await screen.findByRole('alert');
    const raw = sessionStorage.getItem('readyborrow.submission') ?? '';
    expect(Object.keys(JSON.parse(raw)).sort()).toEqual(['digest', 'id']);
    for (const secret of [
      'Pat',
      'Lee',
      '5135550142',
      '555',
      'example.com',
      'Gate',
      '4417',
    ])
      expect(raw).not.toContain(secret);
  });

  it('keeps the submission id when only the formatting of the contact changes', async () => {
    stubLocation();
    const f = stub(() => json({ error: 'payments_unavailable' }, 502));
    await openForm();
    fill();
    pay();
    await screen.findByRole('alert');
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    type('Full name', 'Pat Lee');
    type('Mobile phone', '1 513-555-0142');
    type('Email', ' PAT@Example.com ');
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
    const [a, b] = bookingBodies(f);
    expect(b.submissionId).toBe(a.submissionId);
  });

  it('keeps the submission id when sessionStorage is unavailable', async () => {
    stubLocation();
    const f = stub(() => json({ error: 'payments_unavailable' }, 502));
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    try {
      await openForm();
      fill();
      pay();
      await screen.findByRole('alert');
      await waitFor(() =>
        expect(payButton().hasAttribute('disabled')).toBe(false),
      );
      pay();
      await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
      const [a, b] = bookingBodies(f);
      expect(a.submissionId).toMatch(UUID_V4);
      expect(b.submissionId).toBe(a.submissionId);
    } finally {
      vi.restoreAllMocks();
    }
  });

  it('re-sends the original attempt on "Retry original checkout" after the contact was edited', async () => {
    stubLocation();
    const answers = [
      () => json({ error: 'payments_unavailable' }, 502),
      () => json({ error: 'hold_in_use' }, 409),
      () =>
        json({ bookingId: 'b1', checkoutUrl: 'https://pay.example/s' }, 200),
    ];
    const f = stub(() => answers.shift()!());
    await openForm();
    fill();
    pay();
    await screen.findByRole('alert');
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    // Details changed, and the server answers that the first attempt still holds the dates.
    type('Full name', 'Sam Roe');
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
    const [first, changed] = bookingBodies(f);
    expect(changed.submissionId).not.toBe(first.submissionId);
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    fireEvent.click(
      screen.getByRole('button', { name: 'Retry original checkout' }),
    );
    await waitFor(() =>
      expect(assign).toHaveBeenCalledWith('https://pay.example/s'),
    );
    const sent = bookingBodies(f);
    expect(sent[2].submissionId).toBe(first.submissionId);
    expect(sent[2].contact).toEqual(first.contact);
  });

  it('holds changed details off while the original may be open, without losing the form', async () => {
    stubLocation();
    let inUse = false;
    const f = stub(() =>
      inUse
        ? json({ error: 'hold_in_use' }, 409)
        : json({ error: 'payments_unavailable' }, 502),
    );
    await openForm();
    fill();
    pay();
    await screen.findByRole('alert');
    await waitFor(() =>
      expect(payButton().hasAttribute('disabled')).toBe(false),
    );
    type('Full name', 'Sam Roe');
    inUse = true;
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(2));
    expect((await screen.findByRole('alert')).textContent).toMatch(
      /first checkout attempt may still be open/,
    );
    expect(screen.getByRole('form', { name: 'Booking details' })).toBeTruthy();
    expect(
      screen.getByRole('button', { name: 'Retry original checkout' }),
    ).toBeTruthy();
    // The original's own answer ends the attempt for good.
    fireEvent.click(
      screen.getByRole('button', { name: 'Retry original checkout' }),
    );
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(3));
    await waitFor(() =>
      expect(sessionStorage.getItem('readyborrow.submission')).toBeNull(),
    );
  });

  it('starts a new attempt after the hold was lost (409 hold_in_use)', async () => {
    stubLocation();
    const f = stub(() => json({ error: 'hold_in_use' }, 409));
    await openForm();
    fill();
    pay();
    await waitFor(() => expect(bookingBodies(f)).toHaveLength(1));
    await waitFor(() =>
      expect(sessionStorage.getItem('readyborrow.submission')).toBeNull(),
    );
  });

  it('keeps the button disabled after success, while the page leaves for checkout', async () => {
    stubLocation();
    stub();
    await openForm();
    fill();
    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());
    expect(
      screen
        .getByRole('button', { name: 'Starting checkout…' })
        .hasAttribute('disabled'),
    ).toBe(true);
  });

  it('sends nothing when submitted after the step has been left', async () => {
    stubLocation();
    const f = stub();
    await openForm({ isCurrentStep: () => false });
    fill();
    pay();
    await act(async () => {});
    expect(bookingBodies(f)).toHaveLength(0);
    expect(assign).not.toHaveBeenCalled();
  });

  it('shows no failure and stays on "Starting checkout…" when the step is left during a failing request', async () => {
    stubLocation();
    let current = true;
    let fail!: () => void;
    stub(
      () =>
        new Promise<Response>((resolve) => {
          fail = () => resolve(json({ error: 'payments_unavailable' }, 503));
        }),
    );
    await openForm({ isCurrentStep: () => current });
    fill();
    pay();
    await screen.findByRole('button', { name: 'Starting checkout…' });
    current = false;
    await act(async () => fail());
    expect(screen.queryByRole('alert')).toBeNull();
    expect(
      screen
        .getByRole('button', { name: 'Starting checkout…' })
        .hasAttribute('disabled'),
    ).toBe(true);
    expect(assign).not.toHaveBeenCalled();
  });

  const pageshow = (persisted: boolean) =>
    act(() => {
      window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted }));
    });

  it('works again when the browser restores the page from its back-forward cache', async () => {
    stubLocation();
    const f = stub();
    const { unmount } = await openForm();
    fill();
    pay();
    await waitFor(() => expect(assign).toHaveBeenCalled());

    // A pageshow that is not a restore changes nothing.
    pageshow(false);
    expect(
      screen
        .getByRole('button', { name: 'Starting checkout…' })
        .hasAttribute('disabled'),
    ).toBe(true);

    pageshow(true);
    expect(
      screen
        .getByRole('button', { name: /Pay \$25 deposit/ })
        .hasAttribute('disabled'),
    ).toBe(false);
    // The picker no longer keeps the hold for a booking that is on its way, so leaving releases it again.
    unmount();
    await waitFor(() => expect(releaseCalls(f)).toHaveLength(1));
  });
});
