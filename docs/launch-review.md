# Daywagon launch review checklist

This combines the strategy review, the walkthrough feedback and the founder’s decisions. A checked implementation item means tested in the local checkout. Deployment and live verification are separate milestones.

## Current batch — Beechmont and checkout clarity

- [x] Set the routing hub and map pin to the Census street-address match for 7890 Beechmont Ave, Cincinnati, OH 45255. Label the map origin Beechmont Ave. Verify the entrance on a physical visit.
- [x] Use Extra Space Storage on Beechmont Ave as the scheduled handoff on enabled stages. Include the street address and meet-at-car instructions in booking details.
- [x] Schedule Beechmont customer returns Monday–Friday 6–6:30 pm and Saturday–Sunday 10–10:30 am, Cincinnati time. Allow one shared customer return per day and reserve overlapping staffed windows.
- [x] Label the moving steppers “Extra totes” and “Extra dollies.” Show the pack price and selected equipment totals. Zero refers to extras.
- [x] When an address is the next missing input, let the dates button name and focus that field. Continue to require a current quote before opening dates.
- [x] Explain why checkout verifies the phone customers will use to manage the reservation. Keep prepayment verification, code autofill and the consent disclosure.
- [x] Independent review and CI passed. PR #59 merged and deployed as `3062f43`. Verified the dev health revision, storefront assets, all three pickup prices, and the one-week near-zone quotes of $80 for delivery and $92 for delivery plus collection before tax.
- [ ] Walk the deployed map, handoff instructions and checkout on a physical phone, including delivery followed by customer return. Check the saved return location on the receipt and in Manage reservation.

## Fulfillment wording and zone pricing

- [x] Make both ends of the rental explicit. Use “We deliver”, “We collect” and “We do both” where applicable, and identify when the customer picks up or returns at Beechmont.
- [x] Price by one-way road distance from the Beechmont hub for both products. Compare the complete transport fee before checkout. The standard fee schedule below applies to moving and party rentals. Flex pricing is reserved for future batched routes.

| Road distance to visit | One visit | Two standard visits | Two flexible visits on a batched route |
|---|---:|---:|---:|
| Up to 6 miles | $15 | $27 | $23 |
| Over 6 through 12 miles | $25 | $45 | $38 |
| Over 12 through 20 miles | $40 | $72 | $65 |

When Daywagon handles both ends, each visit costs 90% of its own standard zone fee. For example, delivery 5 miles away and collection 10 miles away cost $13.50 + $22.50 = $36. Beyond 20 miles, add $2.50 per additional started road mile for that visit. The paired discount applies to the zone fees only.

- [ ] Enable flex bookings once the operator has designated actual routes, coverage, dates and spare load/stop capacity for both visits. The current scheduler allows one staffed stop per window.

## Launch decisions and follow-through

- [ ] Support nearby Kentucky and Ohio by road distance. Do not introduce a county allowlist. Confirm tax registration and address-based tax sourcing for both states before charging real customers. Test mixed trips, pickup, quote, hold, and checkout. The current fixed 6.75% remains a launch issue.
- [x] Apply the approved pickup kit rates of $55 for four days, $65 for one week and $95 for two weeks. Show delivery and collection separately. Verify saved quotes, deposit, receipts, map labels, and public prices together.
- [ ] Confirm the pilot’s maximum bookable distance. Keep party merchandise rates and the $35 pickup minimum. Time an actual EV trip including loading, waiting and both drives home.
- [x] Reproduce and fix the clipped party-address menu with a simulated keyboard at 360, 390 and 430 px widths.
- [ ] Verify the keyboard fix on a physical phone. Verify code delivery and returning from Messages once AWS is ready. Exercise payment, refund, receipt email and Manage reservation.
- [x] Explain in the extension FAQ that Daywagon checks availability and confirms the price before the customer decides.
- [ ] Resolve the remaining extension, replacement-charge procedure, contact and balance decisions in Pilot policy and support sign-off before publishing approved terms.
- [ ] The founder supplies publishable photos of the actual moving kit (full stack, separate lids and dolly), and of each rentable party item (folded and set up where applicable, with all game pieces). The founder confirms permission to publish each image. The storefront currently has illustrations, not verified equipment photos.
- [ ] The operator measures the packed 25-tote kit, including separate lids and dolly, and each folded party item or packed game. Record length, width and height in the transport configuration. Confirm on-hand stock by item and the actual cooler capacity and game contents before publishing specifics. Avoid vehicle-fit guarantees.
- [ ] The operator supplies approved arrival directions, including which entrance to use, where to park and how to meet the operator. Verify those directions on site.
- [ ] The operator documents the actual cleaning, inspection and turnaround steps for each equipment type and confirm the scheduling buffer. Do not claim pest-free equipment. The operator verifies the branded domain, mobile payments and monitored support before launch.
- [ ] Test the offer with movers and flooring installers. For the first 5–10 paid jobs, record trips, hours, contribution, how the customer found us, and whether lost bookings were due to price, stock, fit or location.

Optional owner introduction: the founder may supply an approved public name and bio. A portrait is optional and requires permission to publish.

## Decisions to retain or defer

- Keep both rental lines, uniform large totes, the inventory hold, live availability, independent handoff choices, the deposit/balance breakdown and the route map.
- Storage contents are already insured. Founder confirmed Extra Space is good to go. No additional insurance purchase is part of this batch.
- Revisit a smaller kit, additional party packages, a weather-reschedule promise, linen/cooler upsells and buying more stock after actual demand.
- Defer commuter discounts, clean-return rebates, cardboard calculator, additional SMS provider/reminder sequence, automated extensions and referral discounts/QR campaigns until operating evidence supports them.

## Pilot policy and support sign-off

Review the consolidated [pilot draft](http://localhost:5173/?page=terms&version=2026-12-03.pilot-draft) after starting the local storefront with `make dev`. Anyone with the draft URL can view it on a deployment that ships this bundle. Limit this preview to dev until publication approval. It is not linked from checkout and is not the accepted terms version. At cutover pin `2026-12-02.preview.2` to its historical text before updating `TERMS_VERSION`. Do not enable live bookings until legal review and founder sign-off, the notices are published under the approved identity, and the checkout acceptance version points to the approved terms.

- [ ] Confirm the public operator name and publishable business contact/address. Keep private contact details and addresses out of storefront copy. Name the person responsible for support coverage and choose an email-first or email-plus-business-text launch. Decide coverage and escalation before making a response-time promise.
- [ ] Confirm extension increments and price, and whether to decline or manually approve requests against stock and schedule. For late, missed or inaccessible handoffs and weather, choose whether to rebook when available, cancel under the normal terms, or allow a documented exception. Decide when any clock starts and how to handle older return-by bookings. Do not advertise extra fees or weather relief until approved.
- [ ] Approved replacement amounts are chair $15, table $50, cooler $75, tote $20 and dolly $50. Decide the damage versus normal wear threshold, whether to repair or replace, how to document condition and give notice, and how the customer reviews or disputes a proposed charge. Leave cleaning, games, separate lids and other exceptions unpriced. Review liability and the notice and authorization needed for any extra charge before use.
- [ ] Decide the balance-clear deadline and failed-payment escalation, including when to ask the customer to use the payment link. Rehearse paid and unpaid-deposit cancellation, in-cutoff and outside-cutoff refunds, provider-pending or failed refund, and operator cancellation. Verify operator initiation, pending and failed refund follow-up. Reconcile the existing 5–10-business-day and manual follow-up wording with the approved process before launch.
- [ ] Confirm privacy disclosures against the enabled deployment and provider roles. Choose a retention period or deletion trigger for bookings, payment references, verification evidence, quotes, logs, analytics and backups. Decide how customers request access or deletion, how identity is checked without asking for a code, and who resolves requests and recordkeeping exceptions.
- [ ] Rehearse support without sign-in for lost phones, booking lookup, requested extensions and disputes. Choose what evidence establishes ownership, who can authorize changes, and when to escalate. Test that the help link works without exposing booking details, codes or full card numbers. A verification sender is not a support inbox.

### Staged communications verification (future rehearsal only)

1. Approve the public domain and mailbox, confirmation sender, and monitored destination for customer replies. Check that the actual sender/reply path reaches that inbox. If replies are not monitored, approve a separate support link and make the limitation clear. Use the sandbox/capture delivery path first. Check the booking reference, both handoffs, the Manage link and that a duplicate event does not generate a second confirmation.
2. Before any authorized live confirmation rehearsal, verify the configured SES identity, sending permissions and domain authentication in the intended account. With a controlled recipient, check delivery, replies, rejection or bounce handling and the owner's follow-up. Do not equate provider acceptance with inbox delivery.
3. Keep code verification separate from business texting. Follow the [managed verification runbook](sms-registration/README.md) for activation gates and authorized delivery tests. If launching business SMS, first choose a dedicated reply-capable channel, coverage and allowed uses. Verify any required registration and customer disclosures for that channel before activation. With authorized test numbers, check inbound routing, outbound delivery, HELP and opt-out behavior where applicable, and fallback to email. If this is not ready, launch only with an approved monitored email path.

## Cross-border checkout

- [ ] The founder should verify the Ohio vendor license and Kentucky sales and use tax permit, record the filing schedule for each, and obtain an Ohio Finder REST API key. [Ohio licensing](https://tax.ohio.gov/business/ohio-business-taxes/sales-and-use/license/) · [Kentucky registration](https://revenue.ky.gov/Business/Pages/Register-Business.aspx) · [Ohio Finder REST service](https://thefinder.tax.ohio.gov/webservice)
- [ ] Confirm the sourcing rule and tax date for the deposit, balance and any extension, and which rental, add-on, delivery and collection charges enter the taxable amount. For equipment rentals without recurring periodic payments, the general rule uses the place the customer takes possession. Kentucky has a 6% statewide rate and no local sales tax. Ohio Finder resolves rates by location and date. [Ohio sourcing, divisions C and I](https://codes.ohio.gov/ohio-revised-code/section-5739.033) · [Kentucky rental sourcing, section 10](https://apps.legislature.ky.gov/law/kar/titles/103/028/051/) · [Kentucky rates](https://revenue.ky.gov/Business/Sales-Use-Tax/pages/default.aspx)
- [ ] Replace the fixed 6.75% in the shared quote and booking calculation. Use the verified delivery location or the configured handoff facility. Save the jurisdiction, effective date, rate and taxable amount with the booking so a payment retry or later receipt uses the original calculation.
- [ ] For a fixed-term rental under the confirmed possession rule, run quote → hold → checkout → receipt for each case below. Verify the tax against the dated official rate and approved taxable amount, and confirm deposit plus balance equals the displayed total.

| Customer takes possession | End of rental | Expected tax location |
|---|---|---|
| Daywagon delivers in Kentucky | Daywagon collects in Ohio | Kentucky, 6% |
| Daywagon delivers in Ohio | Daywagon collects in Kentucky | Ohio delivery address, dated Finder rate |
| Customer picks up at Beechmont | Daywagon collects in Kentucky | Beechmont handoff address, dated Finder rate |
| Daywagon delivers in Kentucky | Customer returns at Beechmont | Kentucky, 6% |

- [ ] Exercise Ohio Finder timeout and HTTP 200 with no rate. Checkout should take no payment until it can determine tax. Retry an existing booking after a simulated rate change and verify the original stored total and a single deposit charge.

### Rental-tax draft foundation

The offline fixtures exercise all four possession cases above, independent of the end-of-rental stop. The explicit tax quote rejects unresolved tax and stores its source, jurisdiction, date, rate and taxable amount in the booking quote. The saved quote remains unchanged when a new simulated lookup returns a different rate. No credentials or runtime tax endpoint are included. The fixed 6.75% dev estimate remains unchanged and is not a fallback in the explicit-tax path.

The adapter follows the [Ohio Finder REST guide](https://thefinder.tax.ohio.gov/webservice) and [address OpenAPI contract](https://thefinder.tax.ohio.gov/contracts/tax-rates-by-address-1.0.0.json). Before production wiring, confirm the production hostname (the guide and OpenAPI show different hosts), rate units and precision, normalized street matching, and whether additional transit identifiers must be retained. The fixtures assume fractional rates and intentionally reject unconfirmed address matches. The current place seam supplies a label and coordinates, not structured verification for tax. Resolve structured delivery and configured handoff addresses before enabling the path.

Founder and adviser decisions remain open on registrations, which date sets the rate, deposit and balance treatment, taxable lines and optional collection, extensions, and cross-border use. After those decisions, connect quote, hold, checkout and receipt to the approved policy. Verify unresolved-tax checkout blocks payment and that retries use the saved amounts with one deposit charge. No live paths were exercised.

### Offline HTTP rehearsal

Run `cd api && go test ./internal/httpapi -run TestTaxRehearsalCheckout -count=1`. The harness covers Moving and Party for both delivery and self-pickup in Ohio and Kentucky. It injects structured addresses keyed by fixture place IDs and a configured handoff address, then uses fake payments. Deployment startup does not inject this configuration. The fixtures use December 3, 2026 and the whole pre-tax subtotal, including rental, rented extras such as Party games, and visits. These are test assumptions, not approved tax rules. The final stop never sets tax. Unknown addresses and empty Ohio rates block payment. The tests simulate a revised total, a dropped checkout reply, deposit confirmation and a balance charge at the saved amount. The default storefront still uses the legacy estimate.

## Pilot operations rehearsal

Rehearsed locally from `face82c` (#68), with the test changes in this branch. Nothing was deployed. No real payments, bookings or messages were sent.

- **Moving, same reservation.** `TestFourCombinationsEndToEnd` runs quote, timed hold, checkout, simulated paid webhook, captured confirmation, receipt and Manage for all four delivery/pickup and collection/return combinations. The one-week pretax subtotals were $92 for both doorstep stops, $80 for either mixed trip and $65 for both Beechmont handoffs. The receipt and Manage retained the fixture handoff address for customer returns, and the receipt had a scheduled return slot.
- **Party, same reservation.** `TestPartyAvailabilityHoldBookingAndManageFlow` runs quote, availability, Friday/Sunday appointments, hold, checkout, simulated paid webhook, captured confirmation, receipt and Manage, then reschedules to the following weekend. The order was 24 chairs, four tables and two games. Receipt amounts were $246.59 total, $25 deposit and $221.59 due. Manage showed a $25 cancellation refund at 49 hours and $0 at 47 hours. Those two reads did not request a refund.
- **Owner and exceptions, separate scenarios.** `TestWebhookWritesScheduleOnConfirmAndIsIdempotent` and `TestAdminDayOrderAndStopFields` exercised schedule indexing and the authenticated day response. `TestShortPartyDeliveryHoldsBalanceAndExposesCountsOutOnDayStop`, `TestPartyCollectedComparesWithWhatWasLeft` and `TestCollectedAllReturnedIsNotMissing` exercised counts and balance holds. `TestCheckoutCleanFirstFailureRotatesOnlyAfterAListing`, `TestDeliveredWithDeclinedCardStillSucceedsAndRecordsFailure`, `TestAdminChargeBalanceNowRetriesPastTheCap` and `TestManageFakeBalanceFormConfirmsAndSettlesTheSameIntent` exercised payment failure and recovery. `TestCancelFullRefundAtLeast72HoursOut`, `TestUncertainRefundThenRetry` and `TestCustomerCancelRefundsTheBalanceAndDepositIndependently` exercised refund paths. These do not prove one continuous browser-to-owner workflow.
- **How to repeat.** Run `(cd api && go test -count=1 -v ./internal/httpapi)`. The HTTP tests call the real Go handlers and confirmation worker with per-test memory stores, fake routes/places/payments and captured email. Booking flow fixtures grant phone and receipt proof. The separate checkout and reservation verification tests drive the real verification endpoints with fake SMS. Follow the README's phone layout smoke command with the preview URL unset to run built storefront code in headless Chromium against fixture responses. The smoke covers the moving quote and fixture receipt/Manage screens, plus the party quote and address suggestion menu. Passed at 320, 390, 768 and 1280 CSS px with 16 screenshots. The 400 px high viewport used at phone widths simulates lost space, not a native keyboard or a physical phone.

### Field checklist before and during paid pilots

- [ ] On a physical phone, record OS/browser and test the keyboard, address selection, code autofill, switching back from Messages, payment and Manage. Verify the receipt and Manage show the same Beechmont return appointment. Follow the staged communications gates above before any provider test.
- [ ] Walk the Beechmont arrival route from the street pin to the meeting spot. Verify parking, how to identify the operator, arrival instructions, and what happens if either party is late or cannot reach the spot.
- [ ] Time an actual run including loading, both drives, waiting, unloading, returned-item inspection and cleaning. Record the turnaround and confirm the buffer before promising adjacent slots.
- [ ] Physically count saleable stock and loose components, compare with configured counts, and check out and back in one moving kit and one party order. Confirm cargo fit, storage access and how shortages are recorded.
- [ ] Name who monitors support and when, then exercise a controlled inquiry, acknowledgement and escalation through the approved channel. For the first 5–10 paid jobs, log trips, hours, delays, shortages, contribution and acquisition source. Record why bookings were lost and use the evidence to reassess routing and stock.

## Referral pilot shortlist

| Prospect | First discovery question |
|---|---|
| [Moving Cincinnati — Anderson Township](https://www.movingcincinnatioh.com/anderson-township-oh.html) | Where do customers who pack themselves usually get their boxes? |
| [College HUNKS — Amelia](https://www.collegehunkshaulingjunk.com/moving/amelia-oh/) | On your last labor-only move, how did the customer get their boxes? |
| [Amelia Floor Store](https://ameliaflooringcontractor.com/) | On your last occupied-home installation, where did the homeowner put small belongings? |
| [McSwain — Beechmont showroom](https://www.mcswaincarpets.com/locations/cincinnati-northern-kentucky/beechmont/) | When do customers first hear which belongings they need to clear before installation? |

Prospects identified from their service pages. Outreach and paid pilot results are open.

## Customer palette and booking polish

Warm Chalk is the customer page background and Civic Pine anchors the header
and fixed booking bar. Primary actions use Signal Terracotta on light surfaces
and Marigold with charcoal text on Pine. The self-hosted fonts are unchanged.
The collection calendar connects the first handoff to the selected or suggested
end when both are visible, without changing availability. The route map keeps
the Beechmont origin label and distinguishes collection with a dashed line.
