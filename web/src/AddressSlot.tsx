import { AddressField, type PickedAddress } from './AddressField';

function AddressRow(props: {
  label: string;
  value: string;
  onEdit: () => void;
}) {
  return (
    <div class="addr-row">
      <span class="addr-text">
        <span class="addr-label">{props.label}</span>
        <span class="addr-value">{props.value}</span>
      </span>
      <button
        type="button"
        class="addr-edit"
        aria-label={`Edit ${props.label.toLowerCase()}${props.label.toLowerCase().endsWith(' address') ? '' : ' address'}`}
        onClick={props.onEdit}
      >
        Edit
      </button>
    </div>
  );
}

export function AddressSlot(props: {
  id: string;
  label: string;
  summaryLabel: string;
  placeholder: string;
  hidden: boolean;
  editing: boolean;
  value: PickedAddress | null;
  onEdit: () => void;
  onChange: (value: PickedAddress | null) => void;
  onLeave: () => void;
  onCancel: () => void;
}) {
  return (
    <div class="slot" hidden={props.hidden}>
      {props.value && !props.editing ? (
        <AddressRow
          label={props.summaryLabel}
          value={props.value.label}
          onEdit={props.onEdit}
        />
      ) : (
        <AddressField
          id={props.id}
          label={props.label}
          placeholder={props.placeholder}
          value={props.value}
          onChange={props.onChange}
          onLeave={props.editing ? props.onLeave : undefined}
          onCancel={props.editing ? props.onCancel : undefined}
          autoFocus={!props.hidden && props.editing}
        />
      )}
    </div>
  );
}
