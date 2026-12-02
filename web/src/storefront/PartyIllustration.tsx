// A folding table, stacked chairs and a cooler by a green front door, in the same colours as the tote kit.
export function PartyIllustration({
  decorative = false,
}: {
  decorative?: boolean;
}) {
  return (
    <svg
      class="kit-illustration"
      viewBox="0 0 320 200"
      role={decorative ? undefined : 'img'}
      aria-hidden={decorative ? 'true' : undefined}
      aria-label={
        decorative ? undefined : 'A folding table, chairs and a cooler'
      }
    >
      <rect
        x="14"
        y="20"
        width="76"
        height="150"
        rx="6"
        fill="var(--green)"
        stroke="var(--fg)"
        stroke-width="2"
      />
      <circle
        cx="76"
        cy="98"
        r="5"
        fill="var(--sun)"
        stroke="var(--fg)"
        stroke-width="2"
      />
      <path d="M0 170h320" stroke="var(--fg)" stroke-width="2" />
      <rect
        x="110"
        y="110"
        width="120"
        height="10"
        rx="3"
        fill="var(--sun)"
        stroke="var(--fg)"
        stroke-width="2"
      />
      <path
        d="M126 120l-8 50M214 120l8 50"
        stroke="var(--fg)"
        stroke-width="3"
        stroke-linecap="round"
      />
      <g
        stroke="var(--fg)"
        stroke-width="2"
        stroke-linejoin="round"
        fill="var(--green-tint)"
      >
        <rect x="244" y="96" width="34" height="8" rx="2" />
        <rect x="244" y="108" width="34" height="8" rx="2" />
        <rect x="244" y="120" width="34" height="8" rx="2" />
        <path d="M248 128v42M274 128v42" fill="none" stroke-linecap="round" />
      </g>
      <rect
        x="286"
        y="132"
        width="28"
        height="38"
        rx="4"
        fill="var(--green)"
        stroke="var(--fg)"
        stroke-width="2"
      />
      <rect
        x="284"
        y="126"
        width="32"
        height="8"
        rx="3"
        fill="var(--sun)"
        stroke="var(--fg)"
        stroke-width="2"
      />
    </svg>
  );
}
