# Simplicity review checklist

Baseline `983d5bc`. S1–S6 refer to Sol’s numbered findings. N1–N12 refer to Neon’s. An empty box means open, including work in progress. Check a code change only after recording its commit, tests, temporary-dev revision and flow result. Record any rejected proposal with its evidence separately. Deploy and verify each piece before starting the next.

## Storefront first

- [x] S5/N10a — Extract quote snapshot persistence. Verify a restored quote and expiry, product selection and prices.
- [x] S5/N10b — Compute the restored quote key once. Verify refresh/back navigation and stale results.
- [x] S5/N10c — Extract moving controls, retaining keyboard navigation, focus and quote orchestration.
- [ ] N10d — Consolidate the three address slots and isolate quote fetching where useful. Verify independent pickup, collection, party address and stale responses.
- [ ] N11a — Group the frontend by feature in incremental moves. Put shared item presentation in a neutral home. Verify customer, manage and owner entry points after each move.
- [ ] N11b — Give feature CSS clear owners. Check load order and responsive layouts before and after each move.
- [ ] S/N architecture drafts — Publish the extension recipes in ARCHITECTURE.md using the verified final paths.

## Remaining findings

- [ ] S1/N6 — Share product cancellation policy with email and admin. Verify 48/72-hour wording, history and the refund boundary.
- [ ] S2/N1 — Remove obsolete confirmation callbacks and evaluate the unused balance-failure template separately. Preserve failure diagnostics and verify exactly-once queue insertion on replay.
- [ ] S3 — Share return-window classification across HTTP and stock while preserving transaction conditions. Test hybrid trips, self-return and blocked windows.
- [ ] S4/N2 — Use named router dependencies. Verify middleware order, missing providers and configured routes.
- [ ] N5 — Derive noon eligibility from actual window end times. Verify boundary and label independence.
- [ ] N3 — Resolve the pricing fallback waitlist flash. Check endpoint consumers before retiring signup and preserve existing leads.
- [ ] N7 — Share SMS error presentation and consent wording where semantics match. Verify both checkout and lookup flows.
- [ ] N8a — Consolidate submission ID validation. Verify acceptance and rejection at each boundary.
- [ ] N8b — Compare error classification in API startup and balance processing. Preserve log fields and redaction.
- [ ] N9a — Test client retry identity for party product and quantities, including what changes require a new hold.
- [ ] S6/N9b — Evaluate Web Crypto with saved attempts, reloads, unavailable crypto, double submits and concurrent edits. Preserve retry identity and privacy.
- [ ] N4 / Sol plan 7 — Consolidate duplicate SKU definitions and product identifiers in compatible steps. Verify prices, labels, stock, fingerprints, old counts and owner history.
- [ ] N12 — Evaluate a bounded range query for the owner week. Verify day endpoint compatibility, business dates and partial failures.

## Verification log

Each entry records the individual checklist item, test result, deployed revision, observed behavior and any blocker.

- S5/N10a · PR #44, code `1f3a601`, deployed main `9007f29`. Local test/lint/build and CI passed. Dev health and homepage assets matched. Browser smoke restored a moving quote at its original price and timestamp, then rejected and removed the same snapshot aged to 31 minutes.

- S5/N10b · PR #45, code `035fb04`, deployed main `69fdb55`. Tests, lint, build and CI passed. Dev health and linked assets matched. Browser smoke restored the same total and timestamp with zero repeat quote requests, and discarded the 31-minute-old snapshot.

- S5/N10c · PR #46, code `6135d96`, deployed main `c8b19b4`. Local tests, lint, build and CI passed. Dev health and assets matched. A browser verified arrow-key selection and focus, three-bedroom preset quantities, manual override clearing the preset, and a refreshed server quote reflecting the new counts.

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

**Final score:** pending completion and dev verification.
