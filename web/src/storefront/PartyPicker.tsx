import { useRef } from 'preact/hooks';
import type { PartyItems, PartyPricing } from '../api';
import { dollars } from './pricing';
import { Stepper } from './Stepper';

import { PARTY_SKUS, PARTY_ROWS, partyEquipment } from '../shared/items';
export const EMPTY_PARTY: PartyItems = Object.fromEntries(
  PARTY_SKUS.map((key) => [key, 0]),
);

// Guest quick picks fill the steppers: one chair per guest, a table per 6 guests plus one for food.
export const GUEST_PICKS = [16];

export function itemsForGuests(guests: number, cfg: PartyPricing): PartyItems {
  const cap = (sku: string, n: number) => Math.min(n, cfg.items[sku]?.max ?? n);
  return {
    ...EMPTY_PARTY,
    chairs: cap('chairs', guests),
    tables6: cap('tables6', Math.ceil(guests / 6) + 1),
  };
}

// What the picked items cost before delivery and tax.
export function itemsCents(items: PartyItems, cfg: PartyPricing): number {
  return PARTY_SKUS.reduce(
    (sum, sku) => sum + (items[sku] ?? 0) * (cfg.items[sku]?.priceCents ?? 0),
    0,
  );
}

// A party order must include a chair or table. Coolers and games are add-ons.
export const hasPartyBasics = (items: PartyItems) =>
  (items.chairs ?? 0) > 0 || (items.tables6 ?? 0) > 0;

export function PartyPicker(props: {
  cfg: PartyPricing;
  items: PartyItems;
  onChange: (items: PartyItems) => void;
  selfService: boolean;
  selfServiceAvailable?: boolean;
}) {
  const { cfg, items } = props;
  const chairRef = useRef<HTMLInputElement>(null);
  const total = itemsCents(items, cfg);
  const minimum = props.selfService
    ? cfg.pickupMinimumCents
    : cfg.minOrderCents;
  const short = hasPartyBasics(items) && total < minimum;
  const matchedPreset = GUEST_PICKS.find((g) => {
    const p = itemsForGuests(g, cfg);
    return (
      (items.chairs ?? 0) === (p.chairs ?? 0) &&
      (items.tables6 ?? 0) === (p.tables6 ?? 0)
    );
  });
  const isCustom = matchedPreset === undefined && hasPartyBasics(items);
  return (
    <section
      class="party-picker storefront-panel"
      aria-labelledby="party-items-title"
    >
      <h2 id="party-items-title">Choose your equipment</h2>
      <p class="storefront-hint">
        One rental price for the whole weekend. Party dates run Friday through
        Sunday.
      </p>
      <div class="group">
        <span class="group-label" id="guests-label">
          How many guests?
        </span>
        <div class="guest-picks" role="group" aria-labelledby="guests-label">
          {GUEST_PICKS.map((g) => (
            <button
              key={g}
              type="button"
              class={matchedPreset === g ? 'guest-pick on' : 'guest-pick'}
              aria-label={`${g} guests, ${partyEquipment(itemsForGuests(g, cfg))}, ${dollars(itemsCents(itemsForGuests(g, cfg), cfg))}`}
              aria-pressed={matchedPreset === g}
              onClick={() => {
                const preset = itemsForGuests(g, cfg);
                props.onChange({
                  ...items,
                  chairs: preset.chairs,
                  tables6: preset.tables6,
                });
              }}
            >
              {g} guests
              <span>{partyEquipment(itemsForGuests(g, cfg))}</span>
              <span>{dollars(itemsCents(itemsForGuests(g, cfg), cfg))}</span>
            </button>
          ))}
          <button
            type="button"
            class={isCustom ? 'guest-pick on' : 'guest-pick'}
            aria-pressed={isCustom}
            onClick={() => {
              chairRef.current?.focus();
              chairRef.current?.select();
            }}
          >
            Custom
          </button>
        </div>
      </div>
      <div class="addons">
        {PARTY_ROWS.map(({ key: sku, stepperNoun }) => {
          const item = cfg.items[sku];
          if (!item) return null;
          const n = items[sku] ?? 0;
          return (
            <Stepper
              key={sku}
              label={sku === 'coolers' ? `Add a cooler` : item.label}
              price={
                sku === 'coolers'
                  ? `${dollars(item.priceCents)} each · ice not included`
                  : sku === 'fourInARow' || sku === 'stackingBlocks'
                    ? `${dollars(item.priceCents)} for the weekend · add-on`
                    : `${dollars(item.priceCents)} each`
              }
              noun={stepperNoun}
              max={item.max}
              count={n}
              editable
              inputRef={sku === 'chairs' ? chairRef : undefined}
              onChange={(v) =>
                props.onChange({
                  ...items,
                  [sku]: Math.max(0, Math.min(item.max, v)),
                })
              }
            />
          );
        })}
      </div>
      <div class="party-subtotal" aria-live="polite">
        <span>Equipment subtotal</span>{' '}
        <strong>{total ? dollars(total) : '—'}</strong>
      </div>
      <p class="storefront-hint">
        {props.selfService
          ? `${dollars(minimum)} equipment minimum for pick-up and return.`
          : `${dollars(cfg.minOrderCents)} equipment minimum for delivery.`}
      </p>
      {!hasPartyBasics(items) && total > 0 && (
        <p class="party-help" role="status">
          Add at least one chair or table to rent party add-ons.
        </p>
      )}
      {short && (
        <p class="party-help" role="status">
          Add {dollars(minimum - total)} more for{' '}
          {props.selfService ? 'pickup' : 'delivery'}
          {!props.selfService &&
          props.selfServiceAvailable &&
          total >= cfg.pickupMinimumCents
            ? ', or pick up and return it yourself'
            : ''}
          .
        </p>
      )}
    </section>
  );
}
