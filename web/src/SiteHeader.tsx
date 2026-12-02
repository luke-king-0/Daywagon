export function SiteHeader({
  showSections = false,
}: {
  showSections?: boolean;
}) {
  return (
    <header class="site-header">
      <div class="header-inner">
        <a class="brand" href="/?home=1" aria-label="ReadyBorrow home">
          <span class="logo" aria-hidden="true">
            <img src="/favicon.svg" alt="" width="22" height="22" />
          </span>
          <span class="brand-name">ReadyBorrow</span>
        </a>
        <div class="header-nav">
          <a href="/?home=1">Home</a>
          <a class="reservation-nav" href="/?page=reservation">
            Manage my reservation
          </a>
          {showSections && (
            <nav class="header-nav" aria-label="Page sections">
              <a class="nav-extra" href="#how-it-works">
                How it works
              </a>
              <a class="nav-extra" href="#faq">
                FAQ
              </a>
            </nav>
          )}
        </div>
      </div>
    </header>
  );
}
