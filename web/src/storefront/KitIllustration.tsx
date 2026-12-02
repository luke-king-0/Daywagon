function Tote({
  x,
  y,
  small = false,
}: {
  x: number;
  y: number;
  small?: boolean;
}) {
  const width = small ? 54 : 92;
  return (
    <g transform={`translate(${x} ${y})`}>
      <path
        d={`M3 6h${width - 6}l-7 31H10z`}
        fill="var(--green)"
        stroke="var(--fg)"
        stroke-width="2"
        stroke-linejoin="round"
      />
      <path
        d={`M${width * 0.17} 15v13m${width * 0.11} -13v13m${width * 0.44} -13v13m${width * 0.11} -13v13`}
        stroke="var(--green-tint)"
        stroke-opacity=".35"
        stroke-width="2"
        stroke-linecap="round"
      />
      <rect
        width={width}
        height="9"
        rx="3"
        fill="var(--sun)"
        stroke="var(--fg)"
        stroke-width="2"
      />
    </g>
  );
}

export function KitIllustration({
  decorative = false,
}: {
  decorative?: boolean;
}) {
  return (
    <svg
      class="kit-illustration"
      viewBox="0 0 400 250"
      width="400"
      height="250"
      role={decorative ? undefined : 'img'}
      aria-label={
        decorative ? undefined : 'Moving totes and a dolly at a front door'
      }
      aria-hidden={decorative || undefined}
    >
      <circle cx="289" cy="63" r="23" fill="var(--sun)" />
      <path
        d="M51 184V97l131-65 131 65v87"
        fill="var(--bg)"
        stroke="var(--field-border)"
        stroke-width="2"
        stroke-linejoin="round"
      />
      <path
        d="M54 108h259m-259 19h259m-259 19h259m-259 19h259"
        stroke="var(--border)"
        stroke-width="2"
      />
      <path
        d="M42 99l140-70 140 70"
        fill="none"
        stroke="var(--green)"
        stroke-width="5"
        stroke-linecap="round"
        stroke-linejoin="round"
      />
      <rect
        x="135"
        y="75"
        width="94"
        height="111"
        rx="4"
        fill="var(--green-tint)"
        stroke="var(--green)"
        stroke-width="2"
      />
      <rect x="143" y="83" width="78" height="104" rx="3" fill="var(--green)" />
      <rect
        x="156"
        y="97"
        width="52"
        height="33"
        rx="2"
        fill="var(--green-tint)"
      />
      <path
        d="M182 98v31m-25-16h50m-52 57v-26h53v26z"
        fill="none"
        stroke="var(--field-border)"
        stroke-width="2"
      />
      <circle cx="207" cy="140" r="3" fill="var(--sun)" />
      <path
        d="M48 186h282l24 16H31z"
        fill="var(--border)"
        stroke="var(--field-border)"
        stroke-width="2"
        stroke-linejoin="round"
      />
      <path
        d="M36 224h325"
        stroke="var(--field-border)"
        stroke-width="2"
        stroke-linecap="round"
      />
      <g transform="translate(267 103) rotate(12 20 117)">
        <path
          d="M7 28V9q0-7 7-7h16q7 0 7 7v19M7 26v81h30V26M7 49h30M7 72h30M7 105h47q5 0 5 5v4H7"
          fill="none"
          stroke="var(--fg)"
          stroke-width="4"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
        <circle
          cx="12"
          cy="114"
          r="8"
          fill="var(--green)"
          stroke="var(--fg)"
          stroke-width="2"
        />
        <circle
          cx="34"
          cy="114"
          r="8"
          fill="var(--green)"
          stroke="var(--fg)"
          stroke-width="2"
        />
      </g>
      <Tote x={88} y={186} />
      <Tote x={94} y={149} />
      <Tote x={174} y={186} />
      <Tote x={190} y={149} small />
      <Tote x={204} y={112} small />
    </svg>
  );
}
