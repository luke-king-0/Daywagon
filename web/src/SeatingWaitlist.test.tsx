import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/preact';
import { SeatingWaitlist } from './SeatingWaitlist';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });

function stub(res: () => Response | Promise<Response>) {
  const f = vi.fn<(url: string, init?: RequestInit) => Promise<Response>>(() =>
    Promise.resolve(res()),
  );
  vi.stubGlobal('fetch', f);
  return f;
}
const bodies = (f: ReturnType<typeof stub>) =>
  f.mock.calls.map(([, init]) => JSON.parse(init!.body as string));

const type = (label: string | RegExp, value: string) =>
  fireEvent.input(screen.getByLabelText(label), { target: { value } });
const join = () =>
  fireEvent.click(screen.getByRole('button', { name: 'Join the waitlist' }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('seating waitlist', () => {
  it('shows the card with an email, optional month and guests', () => {
    render(<SeatingWaitlist />);
    expect(screen.getByText('Planning a party?')).toBeTruthy();
    expect(
      screen.getByText('Folding tables and chairs are coming.'),
    ).toBeTruthy();
    expect(screen.getByLabelText('Email').getAttribute('type')).toBe('email');
    expect(screen.getByLabelText(/Event month/).getAttribute('type')).toBe(
      'month',
    );
    expect(screen.getByLabelText(/Guests/)).toBeTruthy();
  });

  it('has a honeypot that is out of the tab order and hidden from assistive tech', () => {
    render(<SeatingWaitlist />);
    const input = screen.getByLabelText('Leave this empty');
    expect(input.getAttribute('name')).toBe('rb_extra');
    expect(input.getAttribute('tabindex')).toBe('-1');
    expect(input.getAttribute('autocomplete')).toBe('off');
    expect(input.closest('[aria-hidden="true"]')).toBeTruthy();
  });

  it('sends the honeypot only when something is typed in it', async () => {
    const f = stub(() => json({}, 201));
    render(<SeatingWaitlist />);
    type('Email', 'pat@example.com');
    type('Leave this empty', 'spam.example');
    join();
    await screen.findByRole('status');
    expect(bodies(f)).toEqual([
      { email: 'pat@example.com', product: 'seating', website: 'spam.example' },
    ]);
  });

  it('posts only the email when the rest is blank, then confirms', async () => {
    const f = stub(() => json({}, 201));
    render(<SeatingWaitlist />);
    type('Email', ' pat@example.com ');
    join();
    expect((await screen.findByRole('status')).textContent).toBe(
      "You're on the list. We'll email you when seating opens.",
    );
    expect(f.mock.calls[0][0]).toBe('/api/waitlist');
    expect(bodies(f)).toEqual([
      { email: 'pat@example.com', product: 'seating' },
    ]);
  });

  it('posts the month and guests when given', async () => {
    const f = stub(() => json({}, 201));
    render(<SeatingWaitlist />);
    type('Email', 'pat@example.com');
    type(/Event month/, '2027-06');
    type(/Guests/, '40');
    join();
    await screen.findByRole('status');
    expect(bodies(f)).toEqual([
      {
        email: 'pat@example.com',
        product: 'seating',
        eventMonth: '2027-06',
        guests: 40,
      },
    ]);
  });

  it('rejects a bad email or guest count without posting', async () => {
    const f = stub(() => json({}, 201));
    render(<SeatingWaitlist />);
    type('Email', 'nope');
    join();
    await screen.findByText(/Check your email, month and guests/);
    type('Email', 'pat@example.com');
    type(/Guests/, '0');
    join();
    await screen.findByText(/Check your email, month and guests/);
    expect(screen.getByRole('alert').textContent).toContain('Check your email');
    expect(f).not.toHaveBeenCalled();
  });

  it.each([
    [400, 'invalid_waitlist', 'Check your email, month and guests'],
    [503, 'waitlist_unavailable', 'The waitlist is unavailable right now'],
    [500, '', "We couldn't add you"],
  ])(
    'on %i %s shows a message and lets the customer retry',
    async (status, code, text) => {
      stub(() => json({ error: code }, status));
      render(<SeatingWaitlist />);
      type('Email', 'pat@example.com');
      join();
      await screen.findByText(new RegExp(text));
      expect(
        screen
          .getByRole('button', { name: 'Join the waitlist' })
          .hasAttribute('disabled'),
      ).toBe(false);
    },
  );

  it('shows the generic error when the network fails', async () => {
    stub(() => Promise.reject(new TypeError('Failed to fetch')));
    render(<SeatingWaitlist />);
    type('Email', 'pat@example.com');
    join();
    await screen.findByText(/We couldn't add you/);
  });
});
