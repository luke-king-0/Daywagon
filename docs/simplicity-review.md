# Simplicity review checklist

Baseline `983d5bc`. S1–S6 refer to Sol’s numbered findings. N1–N12 refer to Neon’s. An empty box means open, including work in progress. Check a code change only after recording its commit, tests, temporary-dev revision and flow result. Record any rejected proposal with its evidence separately. Deploy and verify each piece before starting the next.

## Storefront first

- [ ] S5/N10a — Extract quote snapshot persistence. Verify a restored quote and expiry, product selection and prices.
- [ ] S5/N10b — Compute the restored quote key once. Verify refresh/back navigation and stale results.
- [ ] S5/N10c — Extract moving controls, retaining keyboard navigation, focus and quote orchestration.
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
