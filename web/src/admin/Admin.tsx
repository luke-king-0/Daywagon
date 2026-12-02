import { useEffect, useState } from 'preact/hooks';
import { AdminError, adminApi, tokenFromLink } from './adminApi';
import { RecoveryCodes, Title } from './AdminParts';
import { AdminBooking, AdminDay, AdminHome } from './AdminViews';
import { AdminWeek } from './AdminWeek';
import { AdminBlocks } from './AdminBlocks';
import { AdminDevices } from './AdminDevices';
import { createPasskey, getPasskey, PasskeyError } from './webauthn';

type Route =
  | { name: 'home' }
  | { name: 'week' }
  | { name: 'enrol'; token: string }
  | { name: 'day'; date: string }
  | { name: 'booking'; id: string }
  | { name: 'devices' }
  | { name: 'blocks' };

// A malformed escape in the hash must not crash the page: the raw text goes on and the view says it isn't valid.
function decode(part: string): string {
  try {
    return decodeURIComponent(part);
  } catch {
    return part;
  }
}

export function parseRoute(hash: string): Route {
  const [path, query = ''] = hash.replace(/^#/, '').split('?');
  const parts = path.split('/').filter(Boolean); // ['admin', ...]
  const [, a, b] = parts;
  if (a === 'enrol')
    return {
      name: 'enrol',
      token: new URLSearchParams(query).get('token') ?? '',
    };
  if (a === 'day' && b) return { name: 'day', date: decode(b) };
  if (a === 'booking' && b) return { name: 'booking', id: decode(b) };
  if (a === 'week') return { name: 'week' };
  if (a === 'devices') return { name: 'devices' };
  if (a === 'blocks') return { name: 'blocks' };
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
  if (e instanceof PasskeyError && e.kind === 'unsupported')
    return "This browser can't use passkeys.";
  if (e instanceof PasskeyError) return "That didn't work. Try again.";
  return "Couldn't reach the server. Try again.";
}

// Registers a passkey on this phone with an enrol token. Resolves to the recovery codes the first enrolment returns.
// onFinishing runs just before the last call, so a caller can tell a lost reply from an earlier failure.
async function registerPasskey(
  token: string,
  onFinishing?: () => void,
): Promise<string[] | undefined> {
  const begin = await adminApi.enrolBegin(token);
  const credential = await createPasskey(begin.options);
  onFinishing?.();
  const done = await adminApi.enrolFinish(token, begin.challengeId, credential);
  return done.recoveryCodes;
}

function Enrol(props: { token: string; onDone: (to?: string) => void }) {
  // The token lives in this state from the first render on; the URL is cleaned straight away so it can't be
  // shared, bookmarked or left in history.
  const [token] = useState(props.token);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [codes, setCodes] = useState<string[] | null>(null);
  const [added, setAdded] = useState(false);
  // The passkey went in but the reply with the recovery codes never arrived.
  const [lostCodes, setLostCodes] = useState(false);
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
    let finishing = false;
    try {
      const got = await registerPasskey(token, () => (finishing = true));
      if (got && got.length > 0) setCodes(got);
      else setAdded(true);
    } catch (e) {
      if (finishing && (await lostFirstReply())) setLostCodes(true);
      else
        setError(
          e instanceof AdminError && e.status === 401
            ? 'This link has expired or was already used. Make a new one.'
            : signInMessage(e),
        );
    } finally {
      setBusy(false);
    }
  }

  // After a failed finish: are we signed in with no recovery codes? Then the first enrolment went through.
  async function lostFirstReply(): Promise<boolean> {
    try {
      const me = await adminApi.me();
      return me.recoveryCodesRemaining === 0;
    } catch {
      return false;
    }
  }

  if (lostCodes)
    return (
      <div class="step-panel">
        <Title>Passkey added</Title>
        <p class="due">
          Your passkey was added, but the recovery codes didn't come through.
          Make new ones under Devices &amp; recovery.
        </p>
        <button
          type="button"
          class="cta"
          onClick={() => props.onDone('#/admin/devices')}
        >
          Open Devices &amp; recovery
        </button>
      </div>
    );
  if (codes)
    return (
      <div class="step-panel">
        <Title>Save your recovery codes</Title>
        <RecoveryCodes codes={codes} onContinue={() => props.onDone()} />
      </div>
    );
  if (added)
    return (
      <div class="step-panel">
        <Title>Passkey added</Title>
        <button type="button" class="cta" onClick={() => props.onDone()}>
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
      await adminApi.loginFinish(begin.challengeId, credential);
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
    <div class="step-panel owner-signin">
      <a href="/" class="brand">
        <img src="/favicon.svg" width="22" height="22" alt="" /> Daywagon
        storefront
      </a>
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
  const [signOutFailed, setSignOutFailed] = useState(false);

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
        // 503 is "not set up" on a fresh site but also a store hiccup, so it offers a retry.
        else if (e instanceof AdminError && e.status === 503)
          setSession('unavailable');
        else setSession('error');
      },
    );
  }
  useEffect(check, []);

  const expired = () => setSession('out');
  // Only a 2xx or a 401 ends the session here. Any other failure leaves the person signed in, since the
  // session may still be live on the server.
  async function signOut() {
    setSignOutFailed(false);
    try {
      await adminApi.logout();
    } catch (e) {
      if (!(e instanceof AdminError && e.status === 401)) {
        setSignOutFailed(true);
        return;
      }
    }
    setSession('out');
    setPromptPasskey(false);
    location.hash = '#/admin';
  }

  const retry = (message: string) => (
    <div class="step-panel">
      <p class="hint error" role="alert">
        {message}
      </p>
      <button type="button" class="admin-btn" onClick={check}>
        Try again
      </button>
    </div>
  );

  let body;
  if (route.name === 'enrol') {
    body = (
      <Enrol
        token={route.token}
        onDone={(to = '#/admin') => {
          setSession('in');
          location.hash = to;
        }}
      />
    );
  } else if (session === 'checking') {
    body = <p class="hint">Loading…</p>;
  } else if (session === 'unavailable') {
    body = retry("Admin isn't set up on this site yet.");
  } else if (session === 'error') {
    body = retry("Couldn't reach the server. Try again.");
  } else if (session === 'out') {
    body = (
      <SignIn
        onSignedIn={(recovered) => {
          setPromptPasskey(recovered);
          setSession('in');
        }}
      />
    );
  } else if (route.name === 'week') {
    body = <AdminWeek onExpired={expired} />;
  } else if (route.name === 'day') {
    body = <AdminDay key={route.date} date={route.date} onExpired={expired} />;
  } else if (route.name === 'booking') {
    body = <AdminBooking key={route.id} id={route.id} onExpired={expired} />;
  } else if (route.name === 'blocks') {
    body = <AdminBlocks onExpired={expired} />;
  } else if (route.name === 'devices') {
    body = <AdminDevices onExpired={expired} />;
  } else {
    body = <AdminHome onExpired={expired} />;
  }

  const signedIn = session === 'in' && route.name !== 'enrol';
  return (
    <div class="admin-shell">
      <header class="site-header admin-header no-print">
        <div class="header-inner">
          <a class="brand-name" href="#/admin">
            Daywagon admin
          </a>
          {signedIn && (
            <button type="button" class="admin-btn" onClick={signOut}>
              Sign out
            </button>
          )}
        </div>
      </header>
      <main class="page admin">
        {signedIn && signOutFailed && (
          <p class="hint error" role="alert">
            Couldn't sign out. Try again.
          </p>
        )}
        {signedIn && promptPasskey && (
          <AddPasskey onDone={() => setPromptPasskey(false)} />
        )}
        {body}
      </main>
    </div>
  );
}
