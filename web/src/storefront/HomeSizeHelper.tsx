import type { Pricing } from '../api';
import { dollars } from './pricing';

export type Preset = { bigTotes: number; smallTotes: number; dollies: number };
type HomeSize = { label: string } & Preset;

// Presets fill the add-on pack counts, not an alternate kit or an extra fee.
export const HOME_SIZE_PRESETS: HomeSize[] = [
  { label: 'Studio–2 bedrooms', bigTotes: 0, smallTotes: 0, dollies: 0 },
  { label: '3 bedrooms', bigTotes: 2, smallTotes: 1, dollies: 0 },
  { label: '4+ bedrooms', bigTotes: 4, smallTotes: 2, dollies: 1 },
];

const BASE_COUNTS: Preset = { bigTotes: 20, smallTotes: 5, dollies: 1 };

export function movingEquipmentCount(
  key: keyof Preset,
  addOns: Preset,
  pricing: Pricing,
): number {
  const packSize = pricing.addOns.find((item) => item.key === key)?.qty ?? 0;
  return BASE_COUNTS[key] + packSize * addOns[key];
}

export function movingEquipment(addOns: Preset, pricing: Pricing): string {
  const count = (key: keyof Preset) =>
    movingEquipmentCount(key, addOns, pricing);
  const dollies = count('dollies');
  return `${count('bigTotes')} big totes, ${count('smallTotes')} small totes, ${dollies} ${dollies === 1 ? 'dolly' : 'dollies'}`;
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
        Start with a suggested kit. The counts below include everything in your
        rental.
      </p>
      <div class="home-picks" role="group" aria-labelledby="home-size-label">
        {HOME_SIZE_PRESETS.filter(
          (preset, index) =>
            index === 0 ||
            props.pricing.addOns.some(
              (item) =>
                Math.min(item.max, preset[item.key]) >
                Math.min(item.max, HOME_SIZE_PRESETS[index - 1][item.key]),
            ),
        ).map(({ label, ...suggested }) => {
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
