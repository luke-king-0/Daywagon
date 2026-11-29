import { useEffect, useRef, useState } from 'preact/hooks';
import { ApiError, resolvePlace, suggestPlaces, type Suggestion } from './api';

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
  tone: 'drop' | 'pickup';
  value: PickedAddress | null;
  onChange: (value: PickedAddress | null) => void;
  // Focus the input when the field mounts, for Edit on a collapsed address.
  autoFocus?: boolean;
}

// A labelled address input with debounced suggestions in a listbox. Choosing a suggestion resolves it to
// coordinates and reports {placeId, label, lat, lng}; editing the text reports null.
export function AddressField({
  id,
  label,
  tone,
  value,
  onChange,
  autoFocus,
}: Props) {
  // Starts from the picked address, so the field comes back as it was when the page returns to the quote step.
  const [text, setText] = useState(value?.label ?? '');
  const [term, setTerm] = useState('');
  const [lookup, setLookup] = useState<Lookup>('idle');
  const [suggestions, setSuggestions] = useState<Suggestion[]>([]);
  const [pick, setPick] = useState<Pick>('none');
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const pickSeq = useRef(0);
  const input = useRef<HTMLInputElement>(null);
  const listId = `${id}-list`;

  useEffect(() => {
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
  }, [term]);

  function choose(s: Suggestion) {
    const seq = ++pickSeq.current;
    setText(s.label);
    setTerm('');
    setOpen(false);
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

  const listShown = open && lookup === 'ok';

  function onKeyDown(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      setOpen(false);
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
    } else if (listShown && e.key === 'Enter' && active >= 0) {
      e.preventDefault();
      choose(suggestions[active]);
    }
  }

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
  else if (text === '')
    status = `Type at least ${MIN_CHARS} characters, then pick your address.`;
  const isError =
    pick === 'notfound' ||
    pick === 'unavailable' ||
    lookup === 'unavailable' ||
    lookup === 'empty';

  return (
    <div class="address">
      <label for={id}>{label}</label>
      <div class="field">
        <span class={`dot dot--${tone}`} aria-hidden="true" />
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
          maxLength={MAX_CHARS}
          value={text}
          onInput={(e) => {
            // Invalidate any in-flight pick so a late resolve can't land.
            pickSeq.current++;
            setPick('none');
            setOpen(true);
            setText(e.currentTarget.value);
            setTerm(e.currentTarget.value);
            if (value) onChange(null);
          }}
          onFocus={() => setOpen(true)}
          onBlur={() => setOpen(false)}
          onKeyDown={onKeyDown}
        />
      </div>
      <ul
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
      <p
        class={isError ? 'hint error' : value ? 'hint ok' : 'hint'}
        aria-live="polite"
      >
        {status}
      </p>
    </div>
  );
}
