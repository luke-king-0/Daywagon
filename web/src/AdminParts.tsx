import type { ComponentChildren } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';
import { AdminError } from './adminApi';
import { qrPath } from './qr';

const when = new Intl.DateTimeFormat('en-US', {
  timeZone: 'America/New_York',
  dateStyle: 'medium',
  timeStyle: 'short',
});

export function formatWhen(iso: string | null | undefined): string {
  if (!iso) return 'never';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : when.format(d);
}

// The heading takes focus when a view appears, as in the booking steps.
export function Title(props: { children: string }) {
  const ref = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    ref.current?.focus();
  }, [props.children]);
  return (
    <h1 class="step-title" tabIndex={-1} ref={ref}>
      {props.children}
    </h1>
  );
}

interface Loaded<T> {
  data?: T;
  failed: boolean;
  loading: boolean;
  reload: () => void;
}

// Loads admin data. A 401 means the session ended, so it hands control to onExpired instead of showing an error.
export function useAdminData<T>(
  load: () => Promise<T>,
  deps: unknown[],
  onExpired: () => void,
): Loaded<T> {
  const [state, setState] = useState<{
    data?: T;
    failed: boolean;
    loading: boolean;
  }>({ failed: false, loading: true });
  const [n, setN] = useState(0);
  useEffect(() => {
    let live = true;
    setState({ failed: false, loading: true });
    load().then(
      (data) => live && setState({ data, failed: false, loading: false }),
      (e) => {
        if (!live) return;
        if (e instanceof AdminError && e.status === 401) onExpired();
        else setState({ failed: true, loading: false });
      },
    );
    return () => {
      live = false;
    };
  }, [...deps, n]);
  return { ...state, reload: () => setN((v) => v + 1) };
}

export function LoadState(props: {
  state: Loaded<unknown>;
  children: ComponentChildren;
}) {
  const { state } = props;
  if (state.loading) return <p class="hint">Loading…</p>;
  if (state.failed)
    return (
      <div class="admin-card">
        <p class="hint error" role="alert">
          Couldn't load this. Try again.
        </p>
        <button type="button" class="admin-btn" onClick={state.reload}>
          Try again
        </button>
      </div>
    );
  return <>{props.children}</>;
}

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

export function CopyButton(props: { text: string; label: string }) {
  const [state, setState] = useState<'idle' | 'copied' | 'failed'>('idle');
  return (
    <>
      <button
        type="button"
        class="admin-btn"
        onClick={async () =>
          setState((await copyText(props.text)) ? 'copied' : 'failed')
        }
      >
        {props.label}
      </button>
      <span class="sr-only" role="status">
        {state === 'copied'
          ? 'Copied'
          : state === 'failed'
            ? 'Copy failed'
            : ''}
      </span>
      {state === 'copied' && <span class="admin-copied">Copied</span>}
      {state === 'failed' && (
        <span class="admin-copied">Press and hold to copy instead</span>
      )}
    </>
  );
}

// The recovery codes, shown once.
export function RecoveryCodes(props: {
  codes: string[];
  onContinue: () => void;
}) {
  return (
    <div class="admin-card admin-print">
      <p>
        <strong>Save these somewhere safe.</strong> Each code works once if you
        lose your phone. They won't be shown again.
      </p>
      <ol class="admin-codes">
        {props.codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ol>
      <div class="admin-actions no-print">
        <CopyButton text={props.codes.join('\n')} label="Copy codes" />
        <button type="button" class="admin-btn" onClick={() => window.print()}>
          Print codes
        </button>
      </div>
      <button type="button" class="cta no-print" onClick={props.onContinue}>
        Continue
      </button>
    </div>
  );
}

export function QrCode(props: { text: string }) {
  let qr: { path: string; size: number } | null;
  try {
    qr = qrPath(props.text);
  } catch {
    qr = null;
  }
  if (!qr) return null;
  return (
    <svg
      class="admin-qr"
      viewBox={`0 0 ${qr.size} ${qr.size}`}
      role="img"
      aria-label="QR code for the backup phone link"
      shape-rendering="crispEdges"
    >
      <rect width={qr.size} height={qr.size} fill="#fff" />
      <path d={qr.path} fill="#000" />
    </svg>
  );
}
