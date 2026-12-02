import type { RefObject } from 'preact';
import { useLayoutEffect, useRef, useState } from 'preact/hooks';

// A labelled − count + control, shared by the tote add-ons and the party items.
export function Stepper(props: {
  label: string;
  countLabel?: string;
  price: string;
  noun: string;
  max: number;
  count: number;
  onChange: (n: number) => void;
  editable?: boolean;
  inputRef?: RefObject<HTMLInputElement | null>;
}) {
  const { count, noun, max, onChange, editable, inputRef } = props;
  const initialCount = useRef(count);
  const [changed, setChanged] = useState(false);
  useLayoutEffect(() => {
    if (count !== initialCount.current) setChanged(true);
  }, [count]);
  const clamp = (n: number) => Math.max(0, Math.min(max, n));
  return (
    <div class="addon">
      <span class="addon-text">
        <span class="addon-label">{props.label}</span>
        <span class="addon-price">{props.price}</span>
      </span>
      <span class="stepper">
        <button
          type="button"
          aria-label={`Remove ${noun}`}
          disabled={count <= 0}
          onClick={() => onChange(count - 1)}
        >
          −
        </button>
        {editable ? (
          <input
            ref={inputRef}
            type="number"
            inputMode="numeric"
            min={0}
            max={max}
            class="count count-input"
            aria-label={props.countLabel ?? `${props.label} count`}
            value={count}
            onInput={(e) => {
              const raw = e.currentTarget.value.trim();
              if (raw === '') {
                onChange(0);
                return;
              }
              const parsed = Number.parseInt(raw, 10);
              if (Number.isFinite(parsed)) {
                const next = clamp(parsed);
                e.currentTarget.value = String(next);
                onChange(next);
              }
            }}
          />
        ) : (
          <span class="count" aria-live="polite">
            <span key={count} class={changed ? 'count-changed' : undefined}>
              {count}
            </span>
          </span>
        )}
        <button
          type="button"
          aria-label={`Add ${noun}`}
          disabled={count >= max}
          onClick={() => onChange(count + 1)}
        >
          +
        </button>
      </span>
    </div>
  );
}
