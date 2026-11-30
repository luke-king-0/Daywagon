import { useEffect, useState } from 'preact/hooks';
import { AdminError, adminApi, tokenFromLink } from './adminApi';
import { RecoveryCodes, Title } from './AdminParts';
import { AdminBooking, AdminDay, AdminHome } from './AdminViews';
import { AdminDevices } from './AdminDevices';
import { createPasskey, getPasskey, PasskeyError } from './webauthn';

type Route =
  | { name: 'home' }
  | { name: 'enrol'; token: string }
  | { name: 'day'; date: string }
  | { name: 'booking'; id: string }
  | { name: 'devices' };

export function parseRoute(hash: string): Route {
  const [path, query = ''] = hash.replace(/^#/, '').split('?');
  const parts = path.split('/').filter(Boolean); // ['admin', ...]
  const [, a, b] = parts;
  if (a === 'enrol')
    return {
      name: 'enrol',
      token: new URLSearchParams(query).get('token') ?? '',
    };
  if (a === 'day' && b) return { name: 'day', date: decodeURIComponent(b) };
  if (a === 'booking' && b)
    return { name: 'booking', id: decodeURIComponent(b) };
  if (a === 'devices') return { name: 'devices' };
  return { name: 'home' };
}

type Session = 'checking' | 'out' | 'in' | 'unavailable' | 'error';

// The messages for a failed sign-in step.
export function signInMessage(e: unknown): string {
  if (e instanceof AdminError) {
    if (e.status === 401) return "That didn't work. Try again.";
    if (e.status === 429) return 'Too many attempts. Wait 15 minutes.';
    if (e.status === 503) return "Admin isn't set up on this site yet.";
  }
  if (e instanceof PasskeyError && e.message === 'unsupported')
    return "This browser can't use passkeys.";
  if (e instanceof PasskeyError) return "That didn't work. Try again.";
  return "Couldn't reach the server. Try again.";
}

// Registers a passkey on this phone with an enrol token. Resolves to the recovery codes the first enrolment returns.
async function registerPasskey(token: string): Promise<string[] | undefined> {
  const begin = await adminApi.enrolBegin(token);
  const credential = await createPasskey(begin.options);
  const done = await adminApi.enrolFinish(
    token,
    begin.challenge_id,
    credential,
  );
  return done.recovery_codes;
}

function Enrol(props: { token: string; onDone: () => void }) {
  // The token lives in this state from the first render on; the URL is cleaned straight away so it can't be
  // shared, bookmarked or left in history.
  const [token] = useState(props.token);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [codes, setCodes] = useState<string[] | null>(null);
  const [added, setAdded] = useState(false);
  useEffect(() => {
    history.replaceState(
      null,
      '',
      `${location.pathname}${location.search}#/admin/enrol`,
    );
  }, []);

  async function start() {
    setBusy(true);
    setError('');
    try {
      const got = await registerPasskey(token);
      if (got && got.length > 0) setCodes(got);
      else setAdded(true);
    } catch (e) {
      setError(
        e instanceof AdminError && e.status === 401
          ? 'This link has expired or was already used. Make a new one.'
          : signInMessage(e),
      );
    } finally {
      setBusy(false);
    }
  }

  if (codes)
    return (
      <div class="step-panel">
        <Title>Save your recovery codes</Title>
        <RecoveryCodes codes={codes} onContinue={props.onDone} />
      </div>
    );
  if (added)
    return (
      <div class="step-panel">
        <Title>Passkey added</Title>
        <button type="button" class="cta" onClick={props.onDone}>
          Continue
        </button>
      </div>
    );
  return (
    <div class="step-panel">
      <Title>Set up your passkey</Title>
      {token ? (
        <>
          <p class="due">
            This registers a passkey on this phone so you can sign in with your
            fingerprint or face.
          </p>
          <button type="button" class="cta" disabled={busy} onClick={start}>
            {busy ? 'Waiting for your phone…' : 'Add passkey to this phone'}
          </button>
        </>
      ) : (
        <p class="hint error" role="alert">
          This link has no token, or it was already used. Make a new one.
        </p>
      )}
      {error && (
        <p class="hint error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

function SignIn(props: { onSignedIn: (recovered: boolean) => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [recovery, setRecovery] = useState(false);
  const [code, setCode] = useState('');

  async function passkey() {
    setBusy(true);
    setError('');
    try {
      const begin = await adminApi.loginBegin();
      const credential = await getPasskey(begin.options);
      await adminApi.loginFinish(begin.challenge_id, credential);
      props.onSignedIn(false);
    } catch (e) {
      setError(signInMessage(e));
    } finally {
      setBusy(false);
    }
  }

  async function useCode(ev: Event) {
    ev.preventDefault();
    if (!code.trim()) return;
    setBusy(true);
    setError('');
    try {
      await adminApi.loginRecovery(code.trim());
      props.onSignedIn(true);
    } catch (e) {
      setError(signInMessage(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div class="step-panel">
      <Title>Admin sign-in</Title>
      <button type="button" class="cta" disabled={busy} onClick={passkey}>
        Sign in with passkey
      </button>
      {!recovery && (
        <button
          type="button"
          class="link-button"
          onClick={() => setRecovery(true)}
        >
          Use a recovery code
        </button>
      )}
      {recovery && (
        <form class="admin-card bf" onSubmit={useCode}>
          <div class="bf-field">
            <label for="admin-recovery">Recovery code</label>
            <input
              id="admin-recovery"
              type="text"
              autocomplete="off"
              autocapitalize="off"
              spellcheck={false}
              value={code}
              onInput={(e) => setCode((e.target as HTMLInputElement).value)}
            />
          </div>
          <button type="submit" class="admin-btn" disabled={busy}>
            Sign in with code
          </button>
        </form>
      )}
      {error && (
        <p class="hint error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

// After a recovery-code sign-in: put a passkey on this phone, so the next sign-in is one tap.
function AddPasskey(props: { onDone: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  async function add() {
    setBusy(true);
    setError('');
    try {
      const inv = await adminApi.invite();
      await registerPasskey(tokenFromLink(inv.link));
      props.onDone();
    } catch (e) {
      setError(signInMessage(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div class="admin-card" role="region" aria-label="Add a passkey">
      <strong>Add a passkey to this phone</strong>
      <p class="due">
        You signed in with a recovery code. A passkey is faster.
      </p>
      <div class="admin-actions">
        <button type="button" class="admin-btn" disabled={busy} onClick={add}>
          Add passkey
        </button>
        <button type="button" class="link-button" onClick={props.onDone}>
          Not now
        </button>
      </div>
      {error && (
        <p class="hint error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

export function Admin(props: { hash: string }) {
  const route = parseRoute(props.hash);
  const [session, setSession] = useState<Session>('checking');
  const [promptPasskey, setPromptPasskey] = useState(false);

  // Admin pages are never indexed.
  useEffect(() => {
    const meta = document.createElement('meta');
    meta.name = 'robots';
    meta.content = 'noindex';
    document.head.append(meta);
    return () => meta.remove();
  }, []);

  function check() {
    setSession('checking');
    adminApi.me().then(
      () => setSession('in'),
      (e) => {
        if (e instanceof AdminError && e.status === 401) setSession('out');
        else if (e instanceof AdminError && e.status === 503)
          setSession('unavailable');
        else setSession('error');
      },
    );
  }
  useEffect(check, []);

  const expired = () => setSession('out');
  async function signOut() {
    try {
      await adminApi.logout();
    } catch {
      // the cookie is cleared on the server when it can be; either way this view is done
    }
    setSession('out');
    location.hash = '#/admin';
  }

  let body;
  if (route.name === 'enrol') {
    body = (
      <Enrol
        token={route.token}
        onDone={() => {
          setSession('in');
          location.hash = '#/admin';
        }}
      />
    );
  } else if (session === 'checking') {
    body = <p class="hint">Loading…</p>;
  } else if (session === 'unavailable') {
    body = (
      <p class="hint error" role="alert">
        Admin isn't set up on this site yet.
      </p>
    );
  } else if (session === 'error') {
    body = (
      <div class="step-panel">
        <p class="hint error" role="alert">
          Couldn't reach the server. Try again.
        </p>
        <button type="button" class="admin-btn" onClick={check}>
          Try again
        </button>
      </div>
    );
  } else if (session === 'out') {
    body = (
      <SignIn
        onSignedIn={(recovered) => {
          setPromptPasskey(recovered);
          setSession('in');
        }}
      />
    );
  } else if (route.name === 'day') {
    body = <AdminDay date={route.date} onExpired={expired} />;
  } else if (route.name === 'booking') {
    body = <AdminBooking id={route.id} onExpired={expired} />;
  } else if (route.name === 'devices') {
    body = <AdminDevices onExpired={expired} />;
  } else {
    body = (
      <AdminHome onExpired={expired}>
        {promptPasskey && <AddPasskey onDone={() => setPromptPasskey(false)} />}
      </AdminHome>
    );
  }

  return (
    <>
      <header class="site-header no-print">
        <div class="header-inner">
          <a class="brand-name" href="#/admin">
            ReadyBorrow admin
          </a>
          {session === 'in' && route.name !== 'enrol' && (
            <button type="button" class="admin-btn" onClick={signOut}>
              Sign out
            </button>
          )}
        </div>
      </header>
      <main class="page admin">{body}</main>
    </>
  );
}
