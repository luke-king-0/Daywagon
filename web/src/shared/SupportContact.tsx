import { SITE_CONTENT } from './siteContent';

export function SupportContact() {
  const { supportEmail, bookingPhone } = SITE_CONTENT;
  return (
    <div class="support-contact">
      {supportEmail && (
        <a href={`mailto:${supportEmail}`}>Email reservation support</a>
      )}
      {bookingPhone && (
        <a href={`sms:${bookingPhone.replace(/[^\d+]/g, '')}`}>
          Text Daywagon at {bookingPhone}
        </a>
      )}
      {!supportEmail && !bookingPhone && (
        <span>Customer support contact coming before launch.</span>
      )}
    </div>
  );
}
