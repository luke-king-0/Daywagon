import { afterEach, expect, it, vi } from 'vitest';
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/preact';
import { ReservationLookup } from './ReservationAccess';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status });
const resultURL = '/api/reservations/results';
const token = 'reservation-token';
const press = (name: string | RegExp) =>
  fireEvent.click(screen.getByRole('button', { name }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it('texts only an explicitly requested code, then lists and opens a verified reservation', async () => {
  let verified = false;
  const navigate = vi.fn();
  vi.stubGlobal('location', { ...window.location, assign: navigate });
  const fetch = vi.fn((url: string, req?: RequestInit) => {
    const answer = (r: Response) => Promise.resolve(r);
    switch (url) {
      case resultURL:
        return answer(
          verified
            ? json([{ token, date: '2026-12-05', product: 'party' }])
            : json({ error: 'verification_required' }, 401),
        );
      case '/api/reservations/send-code':
        expect(JSON.parse(String(req?.body))).toEqual({ phone: '5135550100' });
        return answer(
          json(
            {
              challengeId: 'challenge',
              expiresIn: 600,
              resendAfter: 30,
              simulated: true,
            },
            202,
          ),
        );
      case '/api/reservations/verify-code': {
        const body = JSON.parse(String(req?.body));
        expect(body).toMatchObject({
          phone: '5135550100',
          challengeId: 'challenge',
        });
        if (body.code !== '123456')
          return answer(json({ error: 'invalid_code' }, 401));
        verified = true;
        return answer(new Response(null, { status: 204 }));
      }
      case '/api/reservations/open':
        expect(JSON.parse(String(req?.body))).toEqual({ token });
        return answer(new Response(null, { status: 204 }));
      default:
        return Promise.reject(new Error(`unexpected ${url}`));
    }
  });
  vi.stubGlobal('fetch', fetch);
  render(<ReservationLookup />);
  const phone = await screen.findByLabelText('Phone number on your booking');
  expect(fetch.mock.calls.map(([url]) => url)).toEqual([resultURL]);
  expect(screen.queryByText(/Party equipment rental/)).toBeNull();
  expect(screen.queryByText(/Text me my reservation link/)).toBeNull();
  expect(
    screen.getByRole<HTMLButtonElement>('button', { name: 'Text me a code' })
      .disabled,
  ).toBe(true);
  fireEvent.input(phone, { target: { value: '5135550100' } });
  press('Text me a code');
  const code = await screen.findByLabelText('One-time code');
  expect(screen.getByText(/private admin SMS outbox/)).toBeTruthy();
  fireEvent.input(code, { target: { value: '654320' } });
  press('Verify code');
  await screen.findByText(/code didn’t work/);
  expect(screen.queryByText(/Party equipment rental/)).toBeNull();
  fireEvent.input(code, { target: { value: '123456' } });
  press('Verify code');
  fireEvent.click(
    await screen.findByRole('button', {
      name: /Party equipment rental · Sat Dec 5/,
    }),
  );
  await waitFor(() =>
    expect(navigate).toHaveBeenCalledWith(`/?manage=${token}`),
  );
});
