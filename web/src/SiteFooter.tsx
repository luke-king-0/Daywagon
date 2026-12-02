import { SupportContact } from './SupportContact';
const BUSINESS_NAME = 'Daywagon Rentals';

// On every view, so the terms and privacy pages are always one tap away.
export function SiteFooter() {
  return (
    <footer class="site-footer">
      <div class="footer-inner">
        <span>
          &copy; {new Date().getFullYear()} {BUSINESS_NAME}
        </span>
        <SupportContact />
        <div class="footer-links">
          <a href="/?page=reservation">Manage reservation</a>
          <nav class="footer-links" aria-label="Legal">
            <a href="/?page=terms">Terms</a>
            <a href="/?page=privacy">Privacy</a>
          </nav>
        </div>
      </div>
    </footer>
  );
}
