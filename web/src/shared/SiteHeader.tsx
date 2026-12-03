export function SiteBrand({ href }: { href: string }) {
  return (
    <a class="brand" href={href} aria-label="Daywagon home">
      <svg width="35" height="23" viewBox="16 17 95 61" aria-hidden="true">
        <path
          fill="currentColor"
          d="M18 38h69l-5 23a6 6 0 0 1-6 5H30a7 7 0 0 1-7-5z"
        />
        <g
          stroke="currentColor"
          fill="none"
          stroke-linecap="round"
          stroke-linejoin="round"
        >
          <path d="M77 62 97 34" stroke-width="4" />
          <path
            d="M0 0C-4-1-7-5-7-10Q-7-13-4-13H4Q7-13 7-10C7-5 4-1 0 0Z"
            transform="translate(97 34) rotate(35)"
            stroke-width="3.5"
          />
        </g>
        <circle fill="currentColor" cx="36" cy="68" r="8" />
        <circle fill="currentColor" cx="71" cy="68" r="8" />
        <g fill="#DA713E">
          <circle cx="36" cy="68" r="3" />
          <circle cx="71" cy="68" r="3" />
        </g>
      </svg>
      <span class="brand-name">Daywagon</span>
    </a>
  );
}

export function SiteHeader({
  showSections = false,
}: {
  showSections?: boolean;
}) {
  return (
    <header class="site-header">
      <div class="header-inner">
        <SiteBrand href="/?home=1" />
        <div class="header-nav">
          <a class="reservation-nav" href="/?page=reservation">
            Manage reservation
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
