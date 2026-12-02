interface Props {
  id: string;
  value: string;
  onInput: (value: string) => void;
}

// A trap for bots. It is moved off-screen rather than hidden with display:none, which bots skip, and kept out of the
// tab order and the accessibility tree so people never meet it. The name means nothing to browser autofill or
// password managers, which would otherwise fill a "website" field and turn a real booking away.
export function Honeypot(props: Props) {
  return (
    <div class="hp-field" aria-hidden="true">
      <label for={props.id}>Leave this empty</label>
      <input
        id={props.id}
        name="rb_extra"
        type="text"
        tabIndex={-1}
        autocomplete="off"
        value={props.value}
        onInput={(e) => props.onInput(e.currentTarget.value)}
      />
    </div>
  );
}
