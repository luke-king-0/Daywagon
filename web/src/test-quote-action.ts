import { screen, waitFor } from '@testing-library/preact';

export function readyQuoteAction(name = 'Pick delivery dates') {
  return waitFor(() => {
    const button = screen.getByRole<HTMLButtonElement>('button', { name });
    if (button.disabled) throw new Error('Quote is still being calculated');
    return button;
  });
}
