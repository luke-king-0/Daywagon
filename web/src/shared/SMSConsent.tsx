import { RequestError } from '../api';
export function smsError(err: unknown, invalidPhone: string): string {
  if (err instanceof RequestError) {
    switch (err.code) {
      case 'invalid_phone':
        return invalidPhone;
      case 'invalid_code':
        return 'That code didn’t work or has expired. Check it or request a new code.';
      case 'resend_too_soon':
        return 'Wait a moment before asking for another code.';
      case 'too_many_attempts':
        return 'Too many attempts. Wait a few minutes and try again.';
    }
  }
  return 'Text messaging is unavailable right now. Try again later or contact us for help.';
}

export function SMSConsent() {
  return (
    <>
      When you request a code, you consent to one automated verification text
      from Daywagon at this number. Message and data rates may apply. Message
      frequency varies with your requests. Reply HELP for help or STOP to
      cancel.{' '}
      <a href="/?page=terms" target="_blank" rel="noopener">
        Terms
      </a>{' '}
      and{' '}
      <a href="/?page=privacy" target="_blank" rel="noopener">
        Privacy
      </a>
      .
    </>
  );
}
