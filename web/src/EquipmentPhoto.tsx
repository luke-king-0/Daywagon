import type { Rent } from './RentSwitch';

export function EquipmentPhoto({ rent }: { rent: Rent }) {
  return (
    <figure class="equipment-photo">
      <svg
        width="28"
        height="28"
        viewBox="0 0 24 24"
        fill="none"
        aria-hidden="true"
      >
        <rect x="3" y="4" width="18" height="16" rx="3" />
        <circle cx="9" cy="9" r="1.5" />
        <path d="m4 17 5-5 4 4 3-4 4 5" />
      </svg>
      <figcaption>
        <strong>
          {rent === 'party'
            ? 'Tables, chairs & cooler'
            : 'Moving totes & dolly'}
        </strong>
        <span>Equipment photo coming soon</span>
      </figcaption>
    </figure>
  );
}
