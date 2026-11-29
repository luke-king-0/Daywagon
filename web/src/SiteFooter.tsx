const BUSINESS_NAME = 'ReadyBorrow Rentals';

// On every view, so the terms and privacy pages are always one tap away.
export function SiteFooter() {
  return (
    <footer class="site-footer">
      <div class="footer-inner">
        <span>
          &copy; {new Date().getFullYear()} {BUSINESS_NAME}
        </span>
        <nav class="footer-links" aria-label="Legal">
          <a href="/?page=terms">Terms</a>
          <a href="/?page=privacy">Privacy</a>
        </nav>
      </div>
    </footer>
  );
}
