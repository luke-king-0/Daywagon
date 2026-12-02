import { useRef } from 'preact/hooks';
import type { PartyItems, PartyPricing } from '../api';
import { dollars } from './pricing';
import { Stepper } from './Stepper';

export const PARTY_SKUS = ['chairs', 'tables6', 'coolers'] as const;
export const EMPTY_PARTY: PartyItems = { chairs: 0, tables6: 0, coolers: 0 };

// Guest quick picks fill the steppers: one chair per guest, a table per 8 guests plus one for food.
export const GUEST_PICKS = [16, 24, 40];

export function itemsForGuests(guests: number, cfg: PartyPricing): PartyItems {
  const cap = (sku: string, n: number) => Math.min(n, cfg.items[sku]?.max ?? n);
  return {
    chairs: cap('chairs', guests),
    tables6: cap('tables6', Math.ceil(guests / 8) + 1),
    coolers: 0,
  };
}

// What the picked items cost before delivery and tax.
export function itemsCents(items: PartyItems, cfg: PartyPricing): number {
  return PARTY_SKUS.reduce(
    (sum, sku) => sum + (items[sku] ?? 0) * (cfg.items[sku]?.priceCents ?? 0),
    0,
  );
}

// True when the order has something worth a trip: a chair or a table (a cooler alone is not).
export const hasPartyBasics = (items: PartyItems) =>
  (items.chairs ?? 0) > 0 || (items.tables6 ?? 0) > 0;

export function partyEquipment(items: PartyItems): string {
  return PARTY_SKUS.flatMap((sku) => {
    const count = items[sku] ?? 0;
    const name =
      sku === 'chairs'
        ? 'chair'
        : sku === 'tables6'
          ? '6-foot table'
          : 'cooler';
    return count > 0 ? [`${count} ${name}${count === 1 ? '' : 's'}`] : [];
  }).join(', ');
}

const NOUN: Record<string, (n: number) => string> = {
  chairs: (n) => (n === 1 ? 'a chair' : `${n} chairs`),
  tables6: (n) => (n === 1 ? 'a table' : `${n} tables`),
  coolers: (n) => (n === 1 ? 'a cooler' : `${n} coolers`),
};

export function PartyPicker(props: {
  cfg: PartyPricing;
  items: PartyItems;
  onChange: (items: PartyItems) => void;
  // Pick-up and return skips the delivery minimum.
  selfService: boolean;
  selfServiceAvailable?: boolean;
}) {
  const { cfg, items } = props;
  const chairRef = useRef<HTMLInputElement>(null);
  const total = itemsCents(items, cfg);
  const short =
    !props.selfService && hasPartyBasics(items) && total < cfg.minOrderCents;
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
              onClick={() => props.onChange(itemsForGuests(g, cfg))}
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
        {PARTY_SKUS.map((sku) => {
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
                  : `${dollars(item.priceCents)} each`
              }
              noun={NOUN[sku]?.(1) ?? item.label}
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
          ? 'No minimum for pick-up and return.'
          : `${dollars(cfg.minOrderCents)} equipment minimum for delivery.`}
      </p>
      {!hasPartyBasics(items) && (items.coolers ?? 0) > 0 && (
        <p class="party-help" role="status">
          Add at least one chair or table. We don&apos;t deliver a cooler on its
          own.
        </p>
      )}
      {short && (
        <p class="party-help" role="status">
          Add {dollars(cfg.minOrderCents - total)} more for delivery
          {props.selfServiceAvailable
            ? ', or pick up and return it yourself'
            : ''}
          .
        </p>
      )}
    </section>
  );
}
