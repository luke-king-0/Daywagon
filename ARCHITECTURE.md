# Daywagon architecture

A customer chooses rental equipment and handoff dates in the Preact storefront. The Go API calculates the quote, checks inventory, creates a hold, and verifies the customer’s phone before checkout. Payment events update the booking. The owner uses the same API to schedule handoffs and manage the balance.

## Repository layout

| Path | Responsibility |
| --- | --- |
| `web/src/App.tsx` | Maps public URLs and owner hash routes to views. Owner, receipt and manage screens load on demand. |
| `web/src/storefront/` | Equipment selection, addresses, quotes, dates, checkout and their tests. QuotePage owns the active booking flow. |
| `web/src/reservation/` | Reservation lookup, receipt, balance return and customer management. |
| `web/src/admin/` | Owner screens, owner API client, passkeys, and tests. |
| `web/src/shared/` | UI and formatting used across features, including item labels, dates, money and map rendering. |
| `web/src/main.tsx` | Mounts the app and sets global stylesheet order. Base styles precede owner and reservation rules, then responsive overrides and customer styling. Keep new feature styles with their component. |
| `web/scripts/` | Browser checks for the built site. |
| `api/cmd/api/` | Wires the local HTTP server and Lambda. Dispatches scheduled events. Other commands under `api/cmd/` seed inventory and generate QR codes. |
| `api/internal/httpapi/` | HTTP routing, authorization, validation, and response shaping. |
| `api/internal/` | Domain packages. Pricing and calendar calculate offers, stock owns holds and capacity, bookings owns booking state, and balance handles post-handoff payments. SMS handles customer verification. Notify delivers queued confirmation emails. |
| `infra/` | Go CDK app, stacks, IAM, alarms, deployment helpers and template tests. |
| `docs/`, `.github/workflows/` | Operational guidance and review records, and CI definitions respectively. The root Makefile supplies the standard test, lint, build and deployment commands. |

## How to add or change something

1. **Customer screen or booking step.** Start in the owning web feature folder. For a new entry URL, register it in `App.tsx`. For a change within the existing funnel, follow the state in `storefront/QuotePage.tsx`. Change `web/src/api.ts` only if the customer API contract changes. Test the component and its navigation through the normal entry point.
2. **Owner action.** Implement the state rule in the owning Go package. Add the authenticated handler and route in `httpapi` following the existing admin actions. Then update `web/src/admin/adminApi.ts`, the owner action component and its tests. Test rejected as well as successful transitions.
3. **Pricing, equipment or availability.** Start with `api/internal/pricing/` or `calendar/`. Check `stock/` for capacity impact and `httpapi/` for the quote/hold representation. For a new party SKU, define its key, order and catalogue entry in `pricing/party.go`, then trace it through inventory seeding, booking persistence, receipts and owner counts. Append new party SKUs after existing catalogue entries to preserve checkout retry identity. Add the matching frontend row in `web/src/shared/items.ts`; the picker, quote key, snapshot restore, and receipt use that order. Update guest presets only if the item belongs in them. Verify old bookings and retries still work.
4. **Payment or verification behavior.** Start in `payments/`, `balance/` or `sms/` under `api/internal/`. Trace the HTTP or webhook caller before changing persisted state. Keep the test fake aligned with the real provider. Exercise retries, expired sessions and duplicate events. Update affected checkout, receipt and manage screens together when the API changes.
5. **Integration or scheduled job.** Put delivery or reconciliation in its owning domain package. Wire it in `api/cmd/api/`. Change `infra/stack.go` for its resources, permissions and schedule. Verify fake-client behavior, the synthesized template and a scoped dev smoke.

Use integer cents for money and America/New_York for business dates. Keep DynamoDB transaction conditions with the writes they protect. Record user-visible behavior with regression tests next to the code. Run `make test lint build` and, for stack changes, `make synth STAGE=dev`.

Rental-tax calculation fixtures live with pricing in `api/internal/pricing/rental_tax*.go`. Use the dated address adapter only with server-verified possession and an explicit taxable amount. Pass the resolved snapshot to `QuoteWithRentalTax` and store the resulting quote with the booking. The HTTP flow uses the legacy estimate unless an offline harness supplies `RouterDeps.TaxRehearsal` with a local/dev fake payment provider. Add structured possession and rate fixtures in `api/internal/httpapi/tax_rehearsal_test.go`. New rehearsal checkouts require the accepted total and save the snapshot before payment. Replays use the saved quote.

Beechmont return windows are defined in calendar and stored as the existing trip pickup date and window ID. Stock counts the return separately on the same versioned day row as staffed stops and checks overlap on admission. Older untimed returns retain their existing representation.
