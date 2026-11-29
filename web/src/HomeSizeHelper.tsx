import { useEffect, useRef, useState } from 'preact/hooks';

export type Preset = { bigTotes: number; smallTotes: number; dollies: number };

type HomeSize = {
  id: string;
  label: string;
  /** Used in the confirmation note, e.g. "a 3-bedroom home". */
  noteName: string;
} & Preset;

// PROPOSED: preset pack counts per home size (each pack is 5 totes, or one dolly). The founder confirms these.
export const HOME_SIZE_PRESETS: HomeSize[] = [
  {
    id: 'studio',
    label: 'Studio',
    noteName: 'a studio',
    bigTotes: 0,
    smallTotes: 0,
    dollies: 0,
  },
  {
    id: '1-2',
    label: '1–2 bedrooms',
    noteName: 'a 1–2 bedroom home',
    bigTotes: 0,
    smallTotes: 0,
    dollies: 0,
  },
  {
    id: '3',
    label: '3 bedrooms',
    noteName: 'a 3-bedroom home',
    bigTotes: 2,
    smallTotes: 1,
    dollies: 0,
  },
  {
    id: '4+',
    label: '4+ bedrooms',
    noteName: 'a 4+ bedroom home',
    bigTotes: 4,
    smallTotes: 2,
    dollies: 1,
  },
];

function describe(p: HomeSize): string {
  const parts: string[] = [];
  if (p.bigTotes) parts.push(`${p.bigTotes * 5} big`);
  if (p.smallTotes) parts.push(`${p.smallTotes * 5} small`);
  let text = parts.join(' and ');
  if (text) text += ' totes';
  if (p.dollies)
    text += `${text ? ' and ' : ''}${p.dollies === 1 ? 'a dolly' : `${p.dollies} dollies`}`;
  if (!text)
    return `The starter kit already covers ${p.noteName}. No extras added. Adjust anytime.`;
  return `We've added ${text} for ${p.noteName}. Adjust anytime.`;
}

const FOCUSABLE = 'button:not([disabled])';

interface Props {
  onChoose: (p: Preset) => void;
}

export function HomeSizeHelper({ onChoose }: Props) {
  const [open, setOpen] = useState(false);
  const [note, setNote] = useState('');
  const trigger = useRef<HTMLButtonElement>(null);
  const dialog = useRef<HTMLDivElement>(null);

  const close = () => {
    setOpen(false);
    trigger.current?.focus();
  };

  useEffect(() => {
    if (open) dialog.current?.querySelector<HTMLElement>(FOCUSABLE)?.focus();
  }, [open]);

  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'Escape') {
      e.stopPropagation();
      close();
      return;
    }
    if (e.key !== 'Tab' || !dialog.current) return;
    const items = Array.from(
      dialog.current.querySelectorAll<HTMLElement>(FOCUSABLE),
    );
    const first = items[0];
    const last = items[items.length - 1];
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus();
    }
  };

  return (
    <div class="helper">
      <button
        type="button"
        class="link-button"
        ref={trigger}
        aria-haspopup="dialog"
        onClick={() => setOpen(true)}
      >
        Not sure how many totes? Tell us your home size
      </button>
      {note && (
        <p class="helper-note" role="status">
          {note}
        </p>
      )}
      {open && (
        <div
          class="sheet-backdrop"
          onClick={(e) => {
            if (e.target === e.currentTarget) close();
          }}
        >
          <div
            class="sheet"
            role="dialog"
            aria-modal="true"
            aria-labelledby="helper-title"
            ref={dialog}
            onKeyDown={onKeyDown}
          >
            <h2 id="helper-title">What size is your home?</h2>
            <p class="sheet-sub">
              We'll pre-fill the extras. You can change them anytime.
            </p>
            <div class="sheet-options">
              {HOME_SIZE_PRESETS.map((p) => (
                <button
                  key={p.id}
                  type="button"
                  class="sheet-option"
                  onClick={() => {
                    onChoose({
                      bigTotes: p.bigTotes,
                      smallTotes: p.smallTotes,
                      dollies: p.dollies,
                    });
                    setNote(describe(p));
                    close();
                  }}
                >
                  {p.label}
                </button>
              ))}
            </div>
            <button type="button" class="sheet-close" onClick={close}>
              Close
            </button>
          </div>
        </div>
      )}
    </div>
  );
}
