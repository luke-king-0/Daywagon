import { useState } from 'preact/hooks';
import { Honeypot } from '../shared/Honeypot';
import { joinWaitlist, RequestError, type WaitlistRequest } from '../api';
import { validEmail } from './BookingForm';

const MAX_GUESTS = 500;

type State = 'idle' | 'sending' | 'done' | 'invalid' | 'unavailable' | 'error';

const MESSAGES: Partial<Record<State, string>> = {
  invalid: 'Check your email, month and guests, then try again.',
  unavailable: 'The waitlist is unavailable right now. Try again later.',
  error: "We couldn't add you. Try again in a moment.",
};

// Interest in folding tables and chairs, which are not for rent yet.
export function SeatingWaitlist() {
  const [email, setEmail] = useState('');
  const [month, setMonth] = useState('');
  const [guests, setGuests] = useState('');
  const [website, setWebsite] = useState('');
  const [state, setState] = useState<State>('idle');

  const submit = async (e: Event) => {
    e.preventDefault();
    if (state === 'sending') return;
    const req: WaitlistRequest = { email: email.trim(), product: 'seating' };
    const g = guests.trim();
    const n = Number(g);
    if (
      !validEmail(email) ||
      (month && !/^\d{4}-(0[1-9]|1[0-2])$/.test(month)) ||
      (g && (!Number.isInteger(n) || n < 1 || n > MAX_GUESTS))
    ) {
      setState('invalid');
      return;
    }
    if (month) req.eventMonth = month;
    if (g) req.guests = n;
    if (website) req.website = website;
    setState('sending');
    try {
      await joinWaitlist(req);
      setState('done');
    } catch (err) {
      const code = err instanceof RequestError ? err.code : '';
      if (code === 'invalid_waitlist') setState('invalid');
      else if (code === 'waitlist_unavailable') setState('unavailable');
      else setState('error');
    }
  };

  return (
    <section class="land-section" id="seating" aria-labelledby="seat-h">
      <div class="seating card-plain">
        <h2 id="seat-h">Planning a party?</h2>
        <p>Folding tables and chairs are coming.</p>
        {state === 'done' ? (
          <p class="seat-ok" role="status">
            You&apos;re on the list. We&apos;ll email you when seating opens.
          </p>
        ) : (
          <form class="seat-form" onSubmit={submit} noValidate>
            <div class="bf-field">
              <label for="seat-email">Email</label>
              <input
                id="seat-email"
                type="email"
                autocomplete="email"
                required
                value={email}
                onInput={(e) => setEmail(e.currentTarget.value)}
              />
            </div>
            <div class="bf-field">
              <label for="seat-month">
                Event month <span class="bf-hint">(optional)</span>
              </label>
              <input
                id="seat-month"
                type="month"
                value={month}
                onInput={(e) => setMonth(e.currentTarget.value)}
              />
            </div>
            <div class="bf-field">
              <label for="seat-guests">
                Guests <span class="bf-hint">(optional)</span>
              </label>
              <input
                id="seat-guests"
                type="number"
                inputMode="numeric"
                min={1}
                max={MAX_GUESTS}
                value={guests}
                onInput={(e) => setGuests(e.currentTarget.value)}
              />
            </div>
            <Honeypot id="seat-website" value={website} onInput={setWebsite} />
            <div role="alert">
              {MESSAGES[state] && <p class="error-box">{MESSAGES[state]}</p>}
            </div>
            <button type="submit" class="cta" disabled={state === 'sending'}>
              {state === 'sending' ? 'Joining…' : 'Join the waitlist'}
            </button>
          </form>
        )}
      </div>
    </section>
  );
}
