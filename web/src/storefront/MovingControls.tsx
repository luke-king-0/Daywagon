import type { Pricing, QuoteRequest } from '../api';
import { dollars, planDurationText } from './pricing';
import { HomeSizeHelper, movingEquipmentCount } from './HomeSizeHelper';
import { Stepper } from './Stepper';

export type MovingPlan = Exclude<QuoteRequest['plan'], 'party-weekend'>;

// Arrow keys move the checked radio, wrapping at the ends (WAI-ARIA radio group).
const ARROW_STEP: Record<string, number> = {
  ArrowRight: 1,
  ArrowDown: 1,
  ArrowLeft: -1,
  ArrowUp: -1,
};
type AddOnKey = keyof QuoteRequest['addOns'];

const ADD_ONS: {
  key: AddOnKey;
  label: string;
  extra: string;
  noun: (qty: number) => string;
}[] = [
  {
    key: 'bigTotes',
    label: 'big totes',
    extra: 'Big tote packs',
    noun: (q) => `${q} big totes`,
  },
  {
    key: 'smallTotes',
    label: 'small totes',
    extra: 'Small tote packs',
    noun: (q) => `${q} small totes`,
  },
  {
    key: 'dollies',
    label: 'dollies',
    extra: 'Extra dollies',
    noun: (q) => (q === 1 ? 'a dolly' : `${q} dollies`),
  },
];

export function MovingControls({
  pricing,
  plan,
  setPlan,
  addOns,
  homePreset,
  onPreset,
  onCount,
}: {
  pricing: Pricing;
  plan: MovingPlan;
  setPlan: (plan: MovingPlan) => void;
  addOns: QuoteRequest['addOns'];
  homePreset: string | null;
  onPreset: (addOns: QuoteRequest['addOns'], label: string) => void;
  onCount: (key: AddOnKey, count: number) => void;
}) {
  return (
    <section
      class="options storefront-panel"
      aria-labelledby="moving-options-title"
    >
      <h2 id="moving-options-title">Build your moving kit</h2>
      <p class="storefront-hint">
        Every kit includes 20 big totes, 5 small totes and a dolly.
      </p>
      <div class="group">
        <span class="group-label" id="plan-label">
          Rental length
        </span>
        <div
          class="segmented segmented--plans"
          role="radiogroup"
          aria-labelledby="plan-label"
          onKeyDown={(e) => {
            const codes = pricing.plans.map((p) => p.code);
            const step = ARROW_STEP[e.key];
            if (!step) return;
            e.preventDefault();
            const next =
              codes[(codes.indexOf(plan) + step + codes.length) % codes.length];
            setPlan(next as MovingPlan);
            // Selection follows focus in a radio group.
            const radios = e.currentTarget.querySelectorAll('button');
            radios[codes.indexOf(next)]?.focus();
          }}
        >
          {pricing.plans.map((p) => (
            <button
              key={p.code}
              type="button"
              role="radio"
              aria-label={`${planDurationText(p.code)} ${dollars(pricing.baseCents + p.extraCents)}`}
              aria-checked={plan === p.code}
              tabIndex={plan === p.code ? 0 : -1}
              class={plan === p.code ? 'on' : ''}
              onClick={() => setPlan(p.code as MovingPlan)}
            >
              <span>{planDurationText(p.code)}</span>
              <strong>{dollars(pricing.baseCents + p.extraCents)}</strong>
            </button>
          ))}
        </div>
      </div>

      <HomeSizeHelper
        pricing={pricing}
        selected={homePreset}
        onChoose={onPreset}
      />
      <div class="group">
        <h3 class="group-label">Adjust your kit</h3>
        <p class="storefront-hint">
          Totals include the basic kit. Add totes in packs or add an extra
          dolly.
        </p>
        <div class="addons">
          {ADD_ONS.map((a) => {
            const pack = pricing.addOns.find((o) => o.key === a.key);
            if (!pack) return null;
            return (
              <Stepper
                key={a.key}
                label={`${movingEquipmentCount(a.key, addOns, pricing)} ${a.key === 'dollies' && movingEquipmentCount(a.key, addOns, pricing) === 1 ? 'dolly' : a.label}`}
                countLabel={`${a.extra} count`}
                price={
                  a.key === 'dollies'
                    ? `${dollars(pack.priceCents)} per extra dolly`
                    : `${pack.qty} per pack · ${dollars(pack.priceCents)} per pack`
                }
                noun={a.noun(pack.qty)}
                max={pack.max}
                count={addOns[a.key]}
                editable
                onChange={(n) =>
                  onCount(a.key, Math.max(0, Math.min(pack.max, n)))
                }
              />
            );
          })}
        </div>
      </div>
    </section>
  );
}
