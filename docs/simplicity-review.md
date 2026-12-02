# Simplicity review checklist

Baseline `983d5bc`. S1–S6 refer to Sol’s numbered findings. N1–N12 refer to Neon’s. An empty box means open, including work in progress. Check a code change only after recording its commit, tests, temporary-dev revision and flow result. Record any rejected proposal with its evidence separately. Related findings can share one PR and one dev deployment. Verify each finding against its own acceptance criteria before closing it, then start the next batch.

## Storefront first

- [x] S5/N10a — Extract quote snapshot persistence. Verify a restored quote and expiry, product selection and prices.
- [x] S5/N10b — Compute the restored quote key once. Verify refresh/back navigation and stale results.
- [x] S5/N10c — Extract moving controls, retaining keyboard navigation, focus and quote orchestration.
- [x] N10d — Consolidate the three address slots and isolate quote fetching where useful. Verify independent pickup, collection, party address and stale responses.
- [x] N11a — Group the frontend by feature in incremental moves. Put shared item presentation in a neutral home. Verify customer, manage and owner entry points after each move.
- [x] N11b — Give feature CSS clear owners. Check load order and responsive layouts before and after each move.
- [x] S/N architecture drafts — Publish the extension recipes in ARCHITECTURE.md using the verified final paths.

## Remaining findings

- [x] S1/N6 — Share product cancellation policy with email and admin. Verify 48/72-hour wording, history and the refund boundary.
- [x] S2/N1 — Remove obsolete confirmation callbacks and evaluate the unused balance-failure template separately. Preserve failure diagnostics and verify exactly-once queue insertion on replay.
- [x] S3 — Share return-window classification across HTTP and stock while preserving transaction conditions. Test hybrid trips, self-return and blocked windows.
- [x] S4/N2 — Use named router dependencies. Verify middleware order, missing providers and configured routes.
- [x] N5 — Derive noon eligibility from actual window end times. Verify boundary and label independence.
- [x] N3 — Resolve the pricing fallback waitlist flash. Check endpoint consumers before retiring signup and preserve existing leads.
- [x] N7 — Share SMS error presentation and consent wording where semantics match. Verify both checkout and lookup flows.
- [x] N8a — Consolidate submission ID validation. Verify acceptance and rejection at each boundary.
- [x] N8b — Compare error classification in API startup and balance processing. Preserve log fields and redaction.
- [x] N9a — Test client retry identity for party product and quantities, including what changes require a new hold.
- [x] S6/N9b — Evaluate Web Crypto with saved attempts, reloads, unavailable crypto, double submits and concurrent edits. Preserve retry identity and privacy.
- [x] N4 / Sol plan 7 — Consolidate duplicate SKU definitions and product identifiers in compatible steps. Verify prices, labels, stock, fingerprints, old counts and owner history.
- [x] N12 — Evaluate a bounded range query for the owner week. Verify day endpoint compatibility, business dates and partial failures.

## Rollout batches after the address editor

| Batch | Findings | Verification focus |
| --- | --- | --- |
| Frontend layout and navigation guide | N11a, N11b, architecture drafts | Check imports, responsive styles and customer, manage and owner entry points against the documented paths. |
| Cancellation policy | S1/N6 | Verify the customer, email and owner views at the same refund boundary. |
| Confirmation and API wiring | S2/N1, S4/N2, N8b | Remove the obsolete callback before migrating dependencies. Exercise confirmation replay, missing providers and balance diagnostics. |
| Availability | S3, N5 | Exercise the same return windows through selection, preflight and stock checks, including noon and blocked windows. |
| Party storefront and inventory | N3, N4 | Verify pricing load/failure, party selection through checkout, existing item identifiers and historical owner counts. |
| Verification and checkout retry | N7, N8a, N9a, S6/N9b | Verify both OTP flows and repeat submissions across reloads. Retain compatible behavior for saved attempts. |
| Owner week | N12 | Verify day/week parity and failure behavior. |

These are proposed batches. Keep a finding open or split a batch if it needs a separate deployment to isolate a regression.

## Verification log

Each entry records the individual checklist item, test result, deployed revision, observed behavior and any blocker.

- S5/N10a · PR #44, code `1f3a601`, deployed main `9007f29`. Local test/lint/build and CI passed. Dev health and homepage assets matched. Browser smoke restored a moving quote at its original price and timestamp, then rejected and removed the same snapshot aged to 31 minutes.

- S5/N10b · PR #45, code `035fb04`, deployed main `69fdb55`. Tests, lint, build and CI passed. Dev health and linked assets matched. Browser smoke restored the same total and timestamp with zero repeat quote requests, and discarded the 31-minute-old snapshot.

- S5/N10c · PR #46, code `6135d96`, deployed main `c8b19b4`. Local tests, lint, build and CI passed. Dev health and assets matched. A browser verified arrow-key selection and focus, three-bedroom preset quantities, manual override clearing the preset, and a refreshed server quote reflecting the new counts.

- N10d · PR #47, code `af0f62d`, deployed main `2e6be89`. Local tests, lint, build and CI passed. Dev health and assets matched. Browser verified separate drafts across product switches, selected both moving addresses, and cancelled a delivery edit without losing either selection. Retained quote fetching beside its state in QuotePage: it coordinates the active input key, result, persisted quote and stale-response cleanup; splitting that effect alone would require passing those dependencies back and forth.

- N11a, N11b, architecture guide · PR #48, code `c1857a3`, deployed main `ed0ab50`. Local test/lint/build and CI passed. Health and homepage assets matched. All 12 screenshots (moving, party, reservation lookup and owner sign-in at 390, 768 and 1280 px) matched the prior deployment byte-for-byte. Owner coverage here was the sign-in screen; authenticated views were covered by local tests.

- S1/N6 · PR #49, code `07875db`, deployed main `7ac96bc`. Dev pricing and both live storefronts returned/displayed 72 hours for moving and 48 for party. Local tests covered the owner prompt, historical descriptions, confirmation email and both 60-hour refund decisions. No real refunds or email sent.
- N8b · Reviewed on `7ac96bc`. Keep the two error classifiers separate. Startup reports AWS service codes; balance processing distinguishes Stripe, timeout, cancellation and ambiguous SNS delivery. A shared implementation would couple different diagnostic contracts. No code change or deploy needed for this finding.

- S4/N2 · PR #50, code `c9e959a`, deployed main `3e4a691`. Tests, lint, build and CI passed. Dev served the expected revision and assets. A real quote restored and expired as expected. Reservation results, the owner day and the private SMS outbox returned 401 without credentials.

- S2/N1 · PR #51, code `46dc5ca`, deployed main `287427f`. Replay and balance diagnostic tests, lint, build and CI passed. Dev health/assets matched. Verified fake checkout, private confirmation email capture, reservation lookup and cancellation.

- N5 · PR #52, code `0afb40c`, deployed main `5dcd511`. Dev health and assets matched. Live weekend availability for delivery and self-pickup returned 720 and 840 minutes for windows ending at noon and 2 pm. The calendar regression covers noon versus 12:01 with identical labels.

### Final combined batch · PR #53

Neon passed reviewed head `f8f6f68`; CI passed and merged main `b5903b2` had the same tree. Dev health and assets matched. Fake checkout, receipt isolation, private confirmation email, phone lookup and cancellation passed. Browser checks covered pending, failed, enabled and disabled party pricing, catalogue price and SMS consent. Dev denied anonymous owner week access. Signed-in owner week/day parity and partial failure were exercised locally. The independent review ran the API suite and 575 web tests. S6/N9b retains the current implementation for the reasons below.

| Finding | Decision and verification |
| --- | --- |
| S3 | Share the attended-return rule across HTTP block checks, slot counting and transaction conditions. Retain the separate legacy migration logic. Run blocked-window, hybrid trip and stock tests. |
| N3 | Show the waitlist only after live pricing confirms party rentals are unavailable. Keep the signup API and existing leads for clients that still use them. |
| N7 | Share verification consent and error wording. Checkout and lookup keep their distinct invalid-phone instructions and help links. |
| N8a | Use the same lowercase UUID-v4 validator at checkout and in the booking store. |
| N9a | The hold fixes the product and item counts. A changed quantity on the same hold is refused by the API. A new hold gets a new retry ID. Preserve existing saved digests and fingerprints. |
| S6/N9b | Retain synchronous SHA-256. Web Crypto digest requires a secure context and a promise. Removing the existing implementation would drop the supported fallback or change how the submit handler captures an attempt before its first await. A second implementation would add complexity. Existing vectors, saved-entry migration and storage failure tests exercise the current path. |
| N4 | Put ordered party SKU identifiers in pricing and reuse them in stock, owner counts, quote lines and fingerprints. Preserve persisted identifiers and historical order. |
| N12 | Add an authenticated fixed seven-day read. Group one schedule range by business date, reuse booking reads across days, and fail the entire request if hydration fails. Compare with daily responses across a month boundary and verify unauthenticated denial. |

## Before and after scorecard

Baseline is the reviewed main revision `983d5bc`, before the first extraction. This is the lead's evidence-based assessment drawing on two independent reviews. Neither reviewer supplied a numerical grade.

| Dimension | Maximum | Baseline | Evidence |
| --- | ---: | ---: | --- |
| Correctness and protection of customer data and money | 25 | 22 | Inventory transactions, payment replay and scoped access have explicit protections. Admin cancellation guidance contradicts party policy. |
| Tests and confidence in changing behavior | 25 | 21 | API, infra and 572 web tests passed. Existing tests missed the admin cutoff discrepancy. Party retry identity needs targeted verification. |
| Readability and navigation | 20 | 14 | Domain packages are recognizable. QuotePage combines persistence, interaction and rendering. Router calls require counting positional arguments. |
| Ease of extending a feature | 20 | 13 | Owner, customer and integration entry points are identifiable. Adding a party SKU requires coordinated edits across pricing, stock and presentation. |
| Simplicity and consistency | 10 | 7 | Confirmation callback plumbing outlived synchronous delivery. Window eligibility depends on display text. |
| **Total** | **100** | **77** | |

For both scores, use the same weights. Full credit requires demonstrated behavior and an obvious path for a representative change. Deduct for concrete defects, missing regression protection, or unnecessary work in that dimension. Open hypotheses warrant investigation and do not count as confirmed defects. At closeout, score the final deployed revision before comparing with baseline. Repeat the cancellation, checkout retry and SKU-extension walkthroughs; cite tests, dev checks and outstanding issues for each revised grade. Completed checklist rows alone earn no points.

**Final score on deployed main `b5903b2`: 85/100 (+8).** Lead assessment using the original weights and two new independent reviews. Neither reviewer assigned a grade.

| Dimension | Before | After | Evidence and remaining limitations |
| --- | ---: | ---: | --- |
| Correctness and protection | 22/25 | 23/25 | Product-specific cancellation deadlines now agree across customer, email and admin surfaces. Receipt and manage money presentation still implement related rules separately. |
| Test confidence | 21/25 | 23/25 | Party hold quantity mismatch and retry identity are covered. Sol passed the API race suite, 575 web tests and CDK tests. Fake checkout through cancellation passed on dev. Authenticated week parity was checked locally. |
| Readability and navigation | 14/20 | 16/20 | Named router dependencies and feature folders make entry points easier to find. Shared date selection remains inside storefront checkout. |
| Ease of extension | 13/20 | 15/20 | Go party keys have a canonical order for pricing and fingerprints. A fourth SKU still requires coordinated edits to browser quote identity, restore and email display. |
| Simplicity and consistency | 7/10 | 8/10 | Confirmation callback removed and party cutoff uses scheduled time. A log-only notifier and repeated request defaults remain. |

### Consolidated follow-up findings

The original twenty decisions were verified within their recorded scopes. N4 is partially resolved across the whole system; the new catalogue finding below tracks the remaining scope. This is a review list, not an approved implementation queue.

| Priority | Finding | Reviewers | Concrete decision |
| --- | --- | --- | --- |
| Fix now | Party catalogue extension | Both | Share ordered metadata across picker, quote key, snapshot restore, display and email where appropriate. Preserve saved fingerprint order. Test adding an item, changing its count, refreshing and rendering its receipt. |
| Fix now | Customer payment summary | Neon | Test both views with the same booking and share common paid/balance calculations. Keep receipt disclosure rules and manage-only states separate. No incorrect current amount was demonstrated. |
| Fix now | Balance-failure notifier | Both | Inline the existing structured log at its current trigger. Remove the forwarding layer while preserving diagnostics and the separate owner email digest. |
| When rental rules change | Request defaults | Sol | Make quote, hold and booking normalize the same rental selection consistently. Preserve endpoint-specific validation order and replay. |
| When scheduling changes | Shared date chooser and feature imports | Both | Give checkout and manage a shared chooser. Keep acquiring holds in checkout. Move phone and money helpers out of storefront components when touching those callers. |
| When checkout or manage changes | Large frontend screens | Neon | Split by behavior. Test which input edits should invalidate a quote versus release a hold before combining their keys. Reuse countdown formatting where practical. |
| When receipt or checkout changes | Go handler file boundaries | Sol | Move receipt reads and checkout reconciliation into named files in the existing HTTP package. Preserve behavior. |
| When retiring the prelaunch offer | Seating waitlist | Neon | Current pricing makes the form unreachable in normal use. Check direct endpoint consumers and retain prior leads before removing the public route. |
| Nit | Unused fields, constants and similar DTOs | Neon | Remove unused template overrides and SKU aliases with nearby work. Similar JSON shapes alone do not warrant coupling owner counts to customer add-ons. |

### Follow-up implementation

The three fix-now items are implemented together, pending independent PR review and dev rollout. Party metadata drives customer selection, quote identity, snapshot restoration and receipts, and the Go catalogue supplies email and stock order. A temporary fourth frontend item passed pricing, refresh and receipt checks. The receipt and Manage views share paid amount and short-delivery classification, with parity assertions over the same stored bookings. Balance failures write the existing structured diagnostic directly at the original trigger. The remaining findings have local TODOs at their next edit points.
