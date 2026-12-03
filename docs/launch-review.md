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
- [ ] Record the approved extension and replacement charges, availability rule and contact channel. Publish them in the FAQ and terms. Decide when the balance must clear and how to handle a failed charge.
- [ ] Get genuine equipment photos and measured cargo dimensions, including loose lids and dolly. Until a kit is physically verified, avoid vehicle-fit guarantees. Confirm stock under Daywagon’s control before promising an instant booking.
- [ ] For public launch, verify branded domain, mobile payment methods, monitored support, product landing pages, actual cleaning steps, pickup directions, and return buffer. Do not claim pest-free equipment.
- [ ] Test the offer with movers and flooring installers. For the first 5–10 paid jobs, record trips, hours, contribution, how the customer found us, and whether lost bookings were due to price, stock, fit or location.

## Decisions to retain or defer

- Keep both rental lines, uniform large totes, the inventory hold, live availability, independent handoff choices, the deposit/balance breakdown and the route map.
- Storage contents are already insured. Founder confirmed Extra Space is good to go. No additional insurance purchase is part of this batch.
- Revisit a smaller kit, additional party packages, a weather-reschedule promise, linen/cooler upsells and buying more stock after actual demand.
- Defer commuter discounts, clean-return rebates, cardboard calculator, additional SMS provider/reminder sequence, automated extensions and referral discounts/QR campaigns until operating evidence supports them.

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
