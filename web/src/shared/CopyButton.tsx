import { useState } from 'preact/hooks';

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

// A button that copies text to the clipboard and says so. The admin pages and the return page both use it, each with
// its own button and note classes.
export function CopyButton(props: {
  text: string;
  label: string;
  buttonClass?: string;
  noteClass?: string;
}) {
  const [state, setState] = useState<'idle' | 'copied' | 'failed'>('idle');
  const note = props.noteClass ?? 'admin-copied';
  return (
    <>
      <button
        type="button"
        class={props.buttonClass ?? 'admin-btn'}
        onClick={async () =>
          setState((await copyText(props.text)) ? 'copied' : 'failed')
        }
      >
        {props.label}
      </button>
      <span class="sr-only" role="status">
        {state === 'copied'
          ? 'Copied'
          : state === 'failed'
            ? 'Copy failed'
            : ''}
      </span>
      {state === 'copied' && <span class={note}>Copied</span>}
      {state === 'failed' && (
        <span class={note}>Press and hold to copy instead</span>
      )}
    </>
  );
}
