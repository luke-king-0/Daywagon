// What the owner counts at the door. The keys are the stock SKUs and the API's count keys (Go: bookings.Counts).

export type ItemCountMap = Record<string, number>;

export interface CountRow {
  key: string;
  label: string;
  noun: string;
  one: string;
  many: string;
}

export const TOTE_ROWS: CountRow[] = [
  {
    key: 'bigTotes',
    label: 'Big totes',
    noun: 'big totes',
    one: 'big tote',
    many: 'big totes',
  },
  {
    key: 'dollies',
    label: 'Dollies',
    noun: 'dollies',
    one: 'dolly',
    many: 'dollies',
  },
];

export const PARTY_ROWS = [
  {
    key: 'chairs',
    stepperNoun: 'a chair',
    label: 'Chairs',
    noun: 'chairs',
    one: 'chair',
    many: 'chairs',
  },
  {
    key: 'tables6',
    stepperNoun: 'a table',
    label: '6 ft tables',
    noun: '6 ft tables',
    one: '6 ft table',
    many: '6 ft tables',
  },
  {
    key: 'coolers',
    stepperNoun: 'a cooler',
    label: 'Coolers',
    noun: 'coolers',
    one: 'cooler',
    many: 'coolers',
  },
  {
    key: 'fourInARow',
    stepperNoun: 'a giant four-in-a-row set',
    label: 'Giant Four-in-a-Row',
    noun: 'giant four-in-a-row sets',
    one: 'giant four-in-a-row set',
    many: 'giant four-in-a-row sets',
  },
  {
    key: 'stackingBlocks',
    stepperNoun: 'a giant stacking block set',
    label: 'Giant Stacking Blocks',
    noun: 'giant stacking block sets',
    one: 'giant stacking block set',
    many: 'giant stacking block sets',
  },
];

export const PARTY_SKUS = PARTY_ROWS.map((row) => row.key);

export function partyEquipment(items: ItemCountMap): string {
  return PARTY_ROWS.filter((row) => (items[row.key] ?? 0) > 0)
    .map(
      (row) => `${items[row.key]} ${items[row.key] === 1 ? row.one : row.many}`,
    )
    .join(', ');
}

export const isParty = (product?: string) => product === 'party';

export const rowsFor = (product?: string): CountRow[] =>
  isParty(product) ? PARTY_ROWS : TOTE_ROWS;

// The count map to start from: a party's items, or a tote booking's packs.
export function itemsOf(x: {
  product?: string;
  items?: ItemCountMap;
  packs: { bigTotes: number; smallTotes: number; dollies: number };
}): ItemCountMap {
  return isParty(x.product) ? (x.items ?? {}) : { ...x.packs };
}

// The actual outbound counts if recorded at delivery, otherwise the ordered counts.
export function deliveredItemsOf(x: {
  product?: string;
  items?: ItemCountMap;
  countsOut?: ItemCountMap;
  packs: { bigTotes: number; smallTotes: number; dollies: number };
}): ItemCountMap {
  if (x.countsOut) return { ...x.countsOut };
  return itemsOf(x);
}

// "24 chairs, 4 6 ft tables, 1 cooler". Zero counts are left out.
export function countsText(counts: ItemCountMap, product?: string): string {
  const parts = rowsFor(product)
    .filter((r) => (counts[r.key] ?? 0) > 0)
    .map((r) => `${counts[r.key]} ${counts[r.key] === 1 ? r.one : r.many}`);
  return parts.join(', ') || (isParty(product) ? 'No items' : 'No packs');
}
