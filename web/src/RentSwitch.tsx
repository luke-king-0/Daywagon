// The "What are you renting?" switch at the top of step 1: two radios, arrow keys move the choice (WAI-ARIA radio group).
export type Rent = 'moving' | 'party';

const OPTIONS: { value: Rent; label: string; sub: string }[] = [
  { value: 'moving', label: 'Moving totes', sub: '1–2 weeks' },
  { value: 'party', label: 'Party tables & chairs', sub: 'One weekend' },
];

export function RentSwitch(props: {
  value: Rent;
  onChange: (r: Rent) => void;
}) {
  return (
    <div class="group rent-switch">
      <span class="group-label" id="rent-label">
        What are you renting?
      </span>
      <div
        class="segmented rent-segmented"
        role="radiogroup"
        aria-labelledby="rent-label"
        onKeyDown={(e) => {
          const step =
            e.key === 'ArrowRight' || e.key === 'ArrowDown'
              ? 1
              : e.key === 'ArrowLeft' || e.key === 'ArrowUp'
                ? -1
                : 0;
          if (!step) return;
          e.preventDefault();
          const i = OPTIONS.findIndex((o) => o.value === props.value);
          const next = (i + step + OPTIONS.length) % OPTIONS.length;
          props.onChange(OPTIONS[next].value);
          e.currentTarget.querySelectorAll('button')[next]?.focus();
        }}
      >
        {OPTIONS.map((o) => (
          <button
            key={o.value}
            type="button"
            role="radio"
            aria-checked={props.value === o.value}
            tabIndex={props.value === o.value ? 0 : -1}
            class={props.value === o.value ? 'on' : ''}
            onClick={() => props.onChange(o.value)}
          >
            <span class="rent-label">{o.label}</span>
            <span class="rent-sub">{o.sub}</span>
          </button>
        ))}
      </div>
    </div>
  );
}
