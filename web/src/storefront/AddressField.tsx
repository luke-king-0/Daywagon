import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks';
import { ApiError, resolvePlace, suggestPlaces, type Suggestion } from '../api';

const MIN_CHARS = 3;
const MAX_CHARS = 100;
const DEBOUNCE_MS = 250;

export interface PickedAddress {
  placeId: string;
  label: string;
  lat: number;
  lng: number;
}

type Lookup = 'idle' | 'loading' | 'ok' | 'empty' | 'unavailable';
type Pick = 'none' | 'resolving' | 'notfound' | 'unavailable';

interface Props {
  id: string;
  label: string;
  value: PickedAddress | null;
  onChange: (value: PickedAddress | null) => void;
  // Focus the input when the field mounts, for Edit on a collapsed address.
  autoFocus?: boolean;
  placeholder?: string;
  // Called when focus leaves the editor as a whole: the input and its Cancel button. Moving between those two does
  // not count, so Tab from the unchanged address to Cancel and on out reports it once, at the end.
  onLeave?: () => void;
  // When editing an existing quoted address, lets the user cancel back to it.
  onCancel?: () => void;
}

// A labelled address input with debounced suggestions in a listbox. Choosing a suggestion resolves it to
// coordinates and reports {placeId, label, lat, lng}; editing the text reports null.
export function AddressField({
  id,
  label,
  value,
  onChange,
  autoFocus,
  placeholder,
  onLeave,
  onCancel,
}: Props) {
  // Starts from the picked address, so the field comes back as it was when the page returns to the quote step.
  const [text, setText] = useState(value?.label ?? '');
  const [term, setTerm] = useState('');
  const [lookup, setLookup] = useState<Lookup>('idle');
  const [lookupAttempt, setLookupAttempt] = useState(0);
  const [suggestions, setSuggestions] = useState<Suggestion[]>([]);
  const [pick, setPick] = useState<Pick>('none');
  const [open, setOpen] = useState(false);
  const [blurred, setBlurred] = useState(false);
  const [active, setActive] = useState(-1);
  const pickSeq = useRef(0);
  const lastSuggestion = useRef<Suggestion | null>(null);
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const editor = useRef<HTMLDivElement>(null);
  // The latest callback, so the listener below, added once, never calls a stale one.
  const leave = useRef(onLeave);
  leave.current = onLeave;
  useEffect(() => {
    const el = editor.current;
    if (!el) return;
    const onFocusOut = (e: FocusEvent) => {
      const to = e.relatedTarget as Node | null;
      if (!to || !el.contains(to)) leave.current?.();
    };
    el.addEventListener('focusout', onFocusOut);
    return () => el.removeEventListener('focusout', onFocusOut);
  }, []);
  const listId = `${id}-list`;
  const hintId = `${id}-hint`;

  // Synchronous focus during commit so Edit opens cleanly before any blur settles.
  useLayoutEffect(() => {
    if (autoFocus) input.current?.focus();
  }, []);

  useEffect(() => {
    const q = term.trim();
    setActive(-1);
    if (q.length < MIN_CHARS) {
      setLookup('idle');
      setSuggestions([]);
      return;
    }
    setLookup('loading');
    const ctrl = new AbortController();
    const timer = setTimeout(() => {
      suggestPlaces(q, ctrl.signal).then(
        (got) => {
          // the signal check also covers a fetch that ignores abort.
          if (ctrl.signal.aborted) return;
          setSuggestions(got);
          setLookup(got.length ? 'ok' : 'empty');
        },
        () => {
          if (ctrl.signal.aborted) return;
          setSuggestions([]);
          setLookup('unavailable');
        },
      );
    }, DEBOUNCE_MS);
    return () => {
      clearTimeout(timer);
      ctrl.abort();
    };
  }, [term, lookupAttempt]);

  function choose(s: Suggestion) {
    const seq = ++pickSeq.current;
    lastSuggestion.current = s;
    setText(s.label);
    setTerm('');
    setOpen(false);
    setBlurred(false);
    setPick('resolving');
    resolvePlace(s.placeId).then(
      (p) => {
        if (seq !== pickSeq.current) return;
        setPick('none');
        onChange({
          placeId: p.placeId,
          label: p.label,
          lat: p.lat,
          lng: p.lng,
        });
      },
      (err) => {
        if (seq !== pickSeq.current) return;
        setPick(
          err instanceof ApiError && err.status === 404
            ? 'notfound'
            : 'unavailable',
        );
      },
    );
  }

  function applyText(next: string) {
    // Invalidate any in-flight pick so a late resolve can't land.
    pickSeq.current++;
    setPick('none');
    setBlurred(false);
    setOpen(true);
    setText(next);
    setTerm(next);
    if (value) onChange(null);
  }

  const listShown = open && lookup === 'ok';

  // A phone keyboard can shrink or pan the visible viewport without resizing the page.
  useLayoutEffect(() => {
    const viewport = window.visualViewport;
    const menu = list.current;
    const field = input.current;
    if (!listShown || !viewport || !menu || !field) return;
    const placeMenu = () => {
      const bounds = field.getBoundingClientRect();
      const above = bounds.top - viewport.offsetTop - 8;
      const below = viewport.offsetTop + viewport.height - bounds.bottom - 8;
      const useAbove = below < menu.scrollHeight && above > below;
      menu.classList.toggle('suggestions-above', useAbove);
      menu.style.setProperty(
        '--available-height',
        Math.max(0, useAbove ? above : below) + 'px',
      );
    };
    placeMenu();
    viewport.addEventListener('resize', placeMenu);
    viewport.addEventListener('scroll', placeMenu);
    window.addEventListener('scroll', placeMenu);
    return () => {
      viewport.removeEventListener('resize', placeMenu);
      viewport.removeEventListener('scroll', placeMenu);
      window.removeEventListener('scroll', placeMenu);
    };
  }, [listShown, suggestions]);

  function onKeyDown(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      if (listShown) setOpen(false);
      else onCancel?.();
    } else if (!listShown && e.key === 'ArrowDown' && lookup === 'ok') {
      e.preventDefault();
      setOpen(true);
      setActive(0);
    } else if (listShown && e.key === 'ArrowDown') {
      e.preventDefault();
      setActive((i) => Math.min(suggestions.length - 1, i + 1));
    } else if (listShown && e.key === 'ArrowUp') {
      e.preventDefault();
      setActive((i) => Math.max(0, i - 1));
    } else if (e.key === 'Enter' && lookup === 'ok' && suggestions.length > 0) {
      // Pressing Enter picks the highlighted suggestion, or the top one if none was highlighted.
      e.preventDefault();
      choose(suggestions[active >= 0 ? active : 0]);
    }
  }

  const trimmed = text.trim();
  const unpicked = !value && trimmed.length > 0 && pick === 'none';
  const unpickedIdle = unpicked && !open && lookup === 'idle';
  const unpickedOk = unpicked && !open && lookup === 'ok';

  const unavailable =
    'Address lookup is unavailable right now. Try again in a moment.';
  let status = '';
  if (pick === 'resolving') status = 'Finding that address…';
  else if (pick === 'notfound')
    status = 'Address not found. Try another suggestion.';
  else if (pick === 'unavailable') status = unavailable;
  else if (lookup === 'loading') status = 'Searching…';
  else if (lookup === 'empty')
    status = 'No matches. Check the spelling or add the town.';
  else if (lookup === 'unavailable') status = unavailable;
  else if (value) status = 'Address confirmed';
  else if (unpickedOk) status = 'Pick an address from the list.';
  else if (unpickedIdle && trimmed.length < MIN_CHARS)
    status = `Type at least ${MIN_CHARS} characters, then pick your address.`;
  else if (unpickedIdle) status = 'Pick an address from the list.';
  else if (text === '')
    status = `Type at least ${MIN_CHARS} characters, then pick your address.`;

  const isError =
    pick === 'notfound' ||
    pick === 'unavailable' ||
    lookup === 'unavailable' ||
    lookup === 'empty' ||
    unpickedOk ||
    (unpickedIdle && blurred);

  const canRetryLookup =
    lookup === 'unavailable' && term.trim().length >= MIN_CHARS;
  const canRetryPick =
    pick === 'unavailable' && lastSuggestion.current !== null;

  return (
    <div class="address" ref={editor}>
      <label for={id}>{label}</label>
      <div class="address-popover">
        <div class="field">
          <input
            ref={input}
            id={id}
            type="text"
            role="combobox"
            autocomplete="street-address"
            aria-autocomplete="list"
            aria-expanded={listShown}
            aria-controls={listId}
            aria-activedescendant={
              listShown && active >= 0 ? `${id}-opt-${active}` : undefined
            }
            aria-describedby={status ? hintId : undefined}
            aria-invalid={isError || undefined}
            placeholder={placeholder}
            maxLength={MAX_CHARS}
            value={text}
            onInput={(e) => applyText(e.currentTarget.value)}
            onFocus={() => {
              setOpen(true);
              setBlurred(false);
            }}
            onBlurCapture={() => {
              setOpen(false);
              setBlurred(true);
            }}
            onKeyDown={onKeyDown}
          />
          {onCancel && (
            <button type="button" class="addr-cancel" onClick={onCancel}>
              Cancel
            </button>
          )}
        </div>
        <ul
          ref={list}
          id={listId}
          role="listbox"
          aria-label={`${label} suggestions`}
          class="suggestions"
          hidden={!listShown}
        >
          {listShown &&
            suggestions.map((s, i) => (
              <li
                key={s.placeId}
                id={`${id}-opt-${i}`}
                role="option"
                aria-selected={i === active}
                class={i === active ? 'active' : ''}
                // keep focus in the input so blur doesn't close the list before the click lands
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => choose(s)}
              >
                {s.label}
              </li>
            ))}
        </ul>
      </div>
      <div class="hint-row">
        <p
          id={hintId}
          class={isError ? 'hint error' : value ? 'hint ok' : 'hint'}
          aria-live="polite"
        >
          {status}
        </p>
        {unpickedOk && suggestions.length > 0 && (
          <button
            type="button"
            class="hint-action"
            onClick={() => {
              setOpen(true);
              setBlurred(false);
              setActive(0);
              input.current?.focus();
            }}
          >
            Show list
          </button>
        )}
        {(canRetryLookup || canRetryPick) && (
          <button
            type="button"
            class="hint-action"
            onClick={() => {
              if (canRetryPick && lastSuggestion.current) {
                choose(lastSuggestion.current);
              } else if (canRetryLookup) {
                setLookupAttempt((n) => n + 1);
              }
            }}
          >
            Try again
          </button>
        )}
      </div>
    </div>
  );
}
