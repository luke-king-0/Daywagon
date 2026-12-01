# ReadyBorrow US SMS handoff and application draft

**Draft, not submitted.** ReadyBorrow is the working name. No AWS resources have been requested, no verification
or customer texts have been sent, and no registration or support case has been filed for this slice.

## What is ready

- Reservation lookup and browser-bound one-time codes, with a fake sender and a private admin outbox.
- Separate optional confirmation and reminder consent, recorded with the time and disclosure version.
- Transactional AWS transport, scoped to one configured origination ARN. It does not require or enable customer
  SMS for the owner integration. The transport commit is `8a33e1ec17ad3c8a6f955ff989a2d050524c8dbd`.
- Mobile consent evidence from the built app with synthetic data. [Lookup](lookup.png),
  [requesting a separate code](verify.png), [optional updates at checkout](updates-consent.png).
  These are working-brand screenshots. Re-capture or confirm that they match the public site before submitting.

## Account, region and the two phone numbers

| Purpose | Proposed environment | What's needed |
| --- | --- | --- |
| Fake rehearsal now | Local or permanent Sandbox `707729288322`, Ohio `us-east-2` | No leased number and no real recipient. Use the authenticated fake outbox. |
| Authorized owner-only carrier rehearsal | Permanent Sandbox `707729288322`, Ohio `us-east-2` | An active, eligible US origination identity and Luke's separately verified destination mobile. Keep customer sending off. |
| Public reservation SMS | Prod `171160171853`, Ohio `us-east-2` | Registered two-way US toll-free origination for the approved use cases, regional production SMS access, final public policies and a working support path. |

The **origination number** is the AWS sending identity customers see and reply to. Luke's **destination mobile**
receives the owner rehearsal and is not the sending number, public HELP number, or an input to customer sign-in.
An owner test to a verified number does not itself need to move the account out of the SMS sandbox. AWS requires an
eligible active originator to verify a real mobile. Simulator numbers cannot verify or deliver to it. Do not lease
a number in the temporary account `542860193559`. Keep real sender resources independent of the disposable app
stack. [AWS sandbox](https://docs.aws.amazon.com/sms-voice/latest/userguide/sandbox.html) ·
[Verified destinations](https://docs.aws.amazon.com/sms-voice/latest/userguide/verify-destination-phone-number.html)

A read-only check on 2026-12-01 showed permanent Sandbox in the SMS sandbox tier, with no phone-number originators
and no verified destination numbers in Ohio. Prod inventory was not checked because its SSO token had expired.
Before any authorized purchase, confirm the chosen account's inventory and whether an existing identity covers the
intended traffic. Ohio supports the SMS and Voice V2 API. [AWS regional endpoints](https://docs.aws.amazon.com/general/latest/gr/end-user-messaging.html)

## Founder inputs

**To request the number (after approval).** Confirm the target account, Ohio region, US message destinations,
two-way SMS, toll-free number type, and estimated monthly volume. Select US-local headquarters if applicable.
The request wizard permits a provisional monthly volume. Confirm price in the review step. Leasing incurs a
recurring fee before the registration is approved and while the number cannot send, so wait to lease the public
number until the application can be completed. [AWS request wizard](https://docs.aws.amazon.com/sms-voice/latest/userguide/phone-numbers-request.html)

**To register the company and use case.**

| Form section | Input or proposed answer |
| --- | --- |
| Company | Exact legal name, entity type, headquarters street/suite, city, state, ZIP, country and active company website. |
| Company identification | If not filing as a sole proprietor, the matching official registration number, type (e.g. EIN) and issuing country. Have matching registration evidence available if verification fails. Enter identification details directly in AWS. |
| Business contact | First and last name, monitored email and phone in `+1…` format. Decide what public number or email customers can actually use for HELP or lost-phone support. |
| Brand and website | Confirm the public brand/DBA used in message bodies and on the site. Supply final website domain, lookup URL, public Privacy URL, public Terms URL and support route. |
| Volume and recipients | US only, people with reservations who request a message or separately opt in. Forecast the volume bracket from expected bookings, average opted-in update messages per booking, and expected lookup, verification and resend requests. No marketing. |
| Opt-in category | Digital form. Use descriptions and screenshots below. |
| Case category | Confirm with AWS whether one registration can cover lookup, OTP and opted-in booking notifications together. Do not file an OTP-only registration and send reminders or owner alerts under it. If separate categories/identities are required, split production routing and registrations before activation. Keep internal owner alerts separate unless expressly approved for the identity. |

AWS's form lists categories separately and requires public, relevant Privacy and Terms URLs for new registrations
submitted on or after September 15, 2026. Final brand/domain and policy URLs are therefore **submission blockers**,
not just launch polish. [AWS registration form](https://docs.aws.amazon.com/sms-voice/latest/userguide/registrations-tfn-register.html) ·
[AWS toll-free use-case rules](https://docs.aws.amazon.com/sms-voice/latest/userguide/registrations-tfn.html)

**For the sandbox owner test.** Luke supplies a mobile he controls in E.164 form, authorizes receiving the
verification/test text, and enters AWS's verification code himself in the console or CLI. Store the verified
number privately for the owner reminder integration. Do not paste the number or code into a PR or chat.
The #34 lead owns the 9 pm Eastern reminder and its integration. There is no owner HTTP endpoint in this slice.

## Console steps when authorized

1. Sign in as a non-root administrator to the approved AWS account. Select **Ohio (us-east-2)**. Open
   [AWS End User Messaging SMS](https://console.aws.amazon.com/sms-voice/). Under **Configurations → Phone
   numbers**, check for an existing number. If authorized to lease, choose **Request originator**, **United States**,
   two-way messaging, and **Toll-free**. Review the number, capabilities and fee before **Request**. In the
   registration prompt enter an internal friendly name and open or save the form.
2. Under **Registrations** open the associated toll-free form. Fill company/contact, messaging purpose,
   website/policy URLs, volume, digital opt-in description and PNG, then paste the applicable samples. Review the
   actual registered scope and do not submit until authorized. AWS says processing can take up to 15 business days.
   [Number request](https://docs.aws.amazon.com/sms-voice/latest/userguide/phone-numbers-request.html) ·
   [Registration process](https://docs.aws.amazon.com/sms-voice/latest/userguide/registrations-tfn.html)
3. For the owner rehearsal only, once there is an active eligible originator, go to **Overview → Quick start →
   Test SMS sending** in the same test account/region. Select the active originator and **Verified number → Verify new
   number**. Luke enters his private mobile in E.164 form, requests the AWS code once authorized, and enters the
   received code himself before **Verify number**. Confirm `VERIFIED` before configuring the recipient. Stop there if
   the owner test send has not separately been authorized.
   [AWS console walkthrough](https://docs.aws.amazon.com/sms-voice/latest/userguide/getting-started-tutorial.html)
4. Before sending to the general public, request **SMS Production Access** for the Prod account in Ohio from AWS
   Support. Use **Account and Billing → Service Quotas → AWS End User Messaging SMS (Pinpoint)**, general limits,
   **SMS Production Access**, requested value **1**. Complete the website, US destinations, use cases, consent
   workflow, and templates. This is independent of number registration. No sandbox exit is requested for fake tests.
   [AWS production access](https://docs.aws.amazon.com/sms-voice/latest/userguide/sandbox.html)

## Draft copy to paste when the inputs are confirmed

**Use case details.** [PUBLIC BRAND] rents moving totes and party equipment to US customers. Reservation holders can
request one text with a reservation sign-in link. On the sign-in page they can separately request a short-lived,
single-use code sent only to the number on that booking. Customers who separately opt in at booking can receive a
confirmation and reminders about their scheduled rental. These messages aren't used for marketing. The public help
page offers an alternate contact route for people who no longer have their phone. We honor carrier opt-outs and
configure a HELP response with our monitored support details.

**Digital opt-in workflow.** At `[SITE]/?page=reservation`, a visitor enters the phone number on their booking and taps
“Text me my reservation link” below the frequency, data-rate, STOP/HELP and policy disclosures. Opening a link does
not send a message. On the separate sign-in screen the customer enters the booking phone and chooses to request a
code. At checkout an initially unchecked checkbox, separate from accepting the rental terms, controls confirmations
and reminders. Terms and Privacy are linked by the checkbox and the checkout records consent only when checked.

**Use three applicable samples in the AWS form.** These are templates, not usable credentials. Add reminder copy
to the use-case details if the form is limited to three samples.

- Lookup — `[PUBLIC BRAND]: Open your reservation link to sign in: [BRANDED SIGN-IN LINK] You'll verify your phone with a separate code. Msg & data rates may apply. Reply STOP to opt out, HELP for help.`
- OTP — `[PUBLIC BRAND]: Your sign-in code is [CODE]. It expires in 10 minutes. Don't share this code. Msg & data rates may apply. Reply STOP to opt out, HELP for help.`
- Booking confirmation — `[PUBLIC BRAND]: Your tote rental is confirmed for Sat, Dec 5 (Sat 8–11 AM). Sign in to manage: [BRANDED SIGN-IN LINK] Message frequency varies. Msg & data rates may apply. Reply STOP to opt out, HELP for help.`
- Reminder — `[PUBLIC BRAND] reminder: Your tote delivery is tomorrow (Sat, Dec 5, Sat 8–11 AM). Sign in to manage: [BRANDED SIGN-IN LINK] Reply STOP to opt out, HELP for help.`
- HELP — `[PUBLIC BRAND]: Need help with your booking? Contact [MONITORED SUPPORT]. Msg & data rates may apply. Reply STOP to opt out.`
- Owner operations (separate approval) — `[PUBLIC BRAND] owner reminder: One rental handoff still needs to be recorded. Open your admin schedule.`

For US toll-free, AWS documents carrier-managed STOP and resubscribe behavior. Do not configure a second STOP
response. Arrange and rehearse HELP and alternate support before public sending. The local keyword tests are not a
carrier integration test. [AWS required keywords](https://docs.aws.amazon.com/sms-voice/latest/userguide/keywords-required.html) ·
[AWS opt-in checklist](https://docs.aws.amazon.com/sms-voice/latest/userguide/registration-help-quickstart.html)

## Application activation and cutover

- No deploy during the 19b rebuild. The dev app only enables the fake when it has a configured site origin and no
  live ARN. After the permitted dev deployment, sign in to admin and inspect `GET /api/admin/dev/sms-outbox`.
  The fake outbox is not a public endpoint. It keeps messages for 10 minutes at the API layer. DynamoDB TTL then
  removes expired rows asynchronously. Use synthetic test bookings and numbers.
- The separate switches are `smsOriginationArn` (transport and ARN-scoped IAM) and `smsCustomerEnabled` (customer
  sending). Neither is set by the current deployment command. Keep the latter false for owner-only rehearsal.
  The lead can use `sms.NewOwnerSender(transport, verifiedE164)` with the private recipient it owns.
- Do not deploy the production customer cutover until the public sender, policies and support path are ready.
  Legacy manage links still go through SMS verification. Old booking-ID-only receipt URLs go to the lookup
  screen. Existing already-issued Stripe URLs aren't revocable by this change. Have the lead review any unexpired
  links previously sent directly. New admin texts lead to verified manage instead of the raw Stripe URL.
- A legacy manage link can verify without the phone index. A legacy booking without a `phoneHash` won't appear in
  phone-only lookup until indexed. Confirm that there are no applicable existing records in a fresh environment or
  plan a separately authorized one-off backfill in accounts with old bookings. Wait for the GSI to become active.
- After both approvals and authorized staging, check lookup, OTP delivery/resends, confirmations and day-before
  reminders, STOP/START/HELP, brand/links, monitored support, and Stripe return/legacy paths. Keep customer
  sending off until that check passes. Never use the public support path to grant access without agreed recovery checks.
