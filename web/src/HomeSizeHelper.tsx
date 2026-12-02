import type { Pricing } from './api';
import { dollars } from './pricing';

export type Preset = { bigTotes: number; smallTotes: number; dollies: number };
type HomeSize = { label: string } & Preset;

// Presets fill the add-on pack counts, not an alternate kit or an extra fee.
export const HOME_SIZE_PRESETS: HomeSize[] = [
  { label: 'Studio', bigTotes: 0, smallTotes: 0, dollies: 0 },
  { label: '1–2 bedrooms', bigTotes: 0, smallTotes: 0, dollies: 0 },
  { label: '3 bedrooms', bigTotes: 2, smallTotes: 1, dollies: 0 },
  { label: '4+ bedrooms', bigTotes: 4, smallTotes: 2, dollies: 1 },
];

export function movingEquipment(addOns: Preset, pricing: Pricing): string {
  const units = (key: keyof Preset) =>
    (pricing.addOns.find((a) => a.key === key)?.qty ?? 0) * addOns[key];
  const dollies = 1 + units('dollies');
  return `${20 + units('bigTotes')} big totes, ${5 + units('smallTotes')} small totes, ${dollies} ${dollies === 1 ? 'dolly' : 'dollies'}`;
}

export function movingExtrasCents(addOns: Preset, pricing: Pricing): number {
  return pricing.addOns.reduce(
    (total, item) => total + addOns[item.key] * item.priceCents,
    0,
  );
}

export function HomeSizeHelper(props: {
  pricing: Pricing;
  selected: string | null;
  onChoose: (p: Preset, label: string) => void;
}) {
  return (
    <div class="group home-presets">
      <h3 class="group-label" id="home-size-label">
        Pick a home size
      </h3>
      <p class="storefront-hint">
        Start with a suggested kit. You can adjust the extras below.
      </p>
      <div class="home-picks" role="group" aria-labelledby="home-size-label">
        {HOME_SIZE_PRESETS.map(({ label, ...suggested }) => {
          const preset: Preset = { bigTotes: 0, smallTotes: 0, dollies: 0 };
          for (const item of props.pricing.addOns)
            preset[item.key] = Math.min(suggested[item.key], item.max);
          const extra = movingExtrasCents(preset, props.pricing);
          return (
            <button
              key={label}
              type="button"
              class="home-pick"
              aria-pressed={props.selected === label}
              onClick={() => props.onChoose(preset, label)}
            >
              <strong>{label}</strong>
              <span>{movingEquipment(preset, props.pricing)}</span>
              <span>{extra ? `+${dollars(extra)}` : 'Included in kit'}</span>
            </button>
          );
        })}
      </div>
    </div>
  );
}
