import { useLayoutEffect, useRef, useState } from 'preact/hooks';

// A labelled − count + control, shared by the tote add-ons and the party items.
export function Stepper(props: {
  label: string;
  price: string;
  noun: string;
  max: number;
  count: number;
  onChange: (n: number) => void;
}) {
  const { count, noun, max, onChange } = props;
  const initialCount = useRef(count);
  const [changed, setChanged] = useState(false);
  useLayoutEffect(() => {
    if (count !== initialCount.current) setChanged(true);
  }, [count]);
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
        <span class="count" aria-live="polite">
          <span key={count} class={changed ? 'count-changed' : undefined}>
            {count}
          </span>
        </span>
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
