import { afterEach, expect, it } from 'vitest';
import { PARTY_ROWS, partyEquipment } from '../shared/items';
import { EMPTY_PARTY, itemsCents } from './PartyPicker';
import { readSavedQuote } from './quoteSnapshot';

afterEach(() => sessionStorage.clear());

it('carries every catalogue item through the quote, reload and receipt', () => {
  for (const row of PARTY_ROWS) {
    expect(EMPTY_PARTY[row.key]).toBe(0);
    const items = { [row.key]: 2 };
    const pricing = {
      items: { [row.key]: { label: row.label, max: 3, priceCents: 350 } },
      deliveryCents: 0,
      minOrderCents: 0,
      pickupMinimumCents: 3500,
    };
    expect(itemsCents(items, pricing)).toBe(700);
    sessionStorage.setItem(
      'rb.quote.v2',
      JSON.stringify({
        savedAt: Date.now(),
        plan: '1w',
        addOns: {},
        party: { items },
        result: { totalCents: 700, lines: [] },
      }),
    );
    const restored = readSavedQuote()?.party?.items;
    expect(restored?.[row.key]).toBe(2);
    expect(partyEquipment(restored ?? {})).toBe(`2 ${row.many}`);
  }
});
