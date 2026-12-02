# Daywagon managed verification codes

**Live activation is pending.** The Ohio Sandbox account has a six-digit code policy; AWS denied sender creation. In temporary dev AWS created the policy and rejected the sender during activation with `ACCESS_DENIED_CONTACT_SUPPORT`. Luke opened a support case. No live code has been sent. Dev uses the private test-code inbox. The managed sender is for verification; booking confirmations go by email.

## What customers do

- Before paying a deposit or submitting a booking for owner review, customers request a code on the mobile number entered for their active hold. Correcting the number requires verifying it again.
- A saved or forwarded reservation link opens a sign-in screen. A customer explicitly asks for a one-time code on
  the number on the booking. Opening the link does not text anyone or disclose booking details.
- Without a link, the customer uses **Find my reservation**. The same explicit code request verifies their phone.
  Only then does the browser show the verified phone's reservations. Choosing one exchanges the short-lived
  directory grant for a session scoped to that booking. Looking up a different booking later requires verification
  again. Manage APIs, deposit and balance access never accept the directory grant directly.
- Neither checkout nor the verification screen subscribes a customer to texts. The verification form presents
  the one-code disclosure beside the submit action, with Terms, Privacy, and an alternate support page.

The backend asks AWS to generate and validate codes. It stores the opaque request reference, not the real code.
Daywagon still owns browser/booking binding, attempt limits, resend cooldowns, and one-use exchange. The
challenge expires after 10 minutes and permits up to five checks. The booking session lasts up to two hours.
For matched explicit requests, the consent evidence row records the hashed phone, disclosure version
`notify-otp-v1`, timestamp, opaque reference, and a 90-day TTL. It contains no raw phone or code. Confirm the
retention policy before launch. The dev code inbox is separate and short-lived.

## What we verified in Ohio

- The permanent Sandbox account `707729288322` in `us-east-2` returned no Notify configurations and zero
  code policies in a read-only check on 2026-12-01. Both the SMS Voice V2 and newer managed-code endpoints
  answered. The live `ListNotifyCountries` response listed US SMS code verification for Basic and Advanced,
  with `CustomerOwnedIdentityRequired: false`. Prod `171160171853` was not inspected because its SSO token
  expired.
- Start in permanent Sandbox, not in the disposable legacy account. Use Ohio for the eventual Prod configuration,
  too. AWS manages the originator and pre-approved template. No sending number lease, custom message body, reminders,
  or owner-mobile setup is needed here.
- AWS documents a Basic ceiling of 200 messages a day and one transaction per second per configuration.
  AWS fraud filtering is automatic. Monitor delivery and quota before seeking an Advanced-tier upgrade.
  [Notify setup](https://docs.aws.amazon.com/end-user-messaging/latest/userguide/nx-notify.html) ·
  [Supported countries](https://docs.aws.amazon.com/sms-voice/latest/userguide/notify-countries.html) ·
  [Notify tiers](https://docs.aws.amazon.com/sms-voice/latest/userguide/notify-tiers.html)

## Authorized setup later

1. In the [AWS End User Messaging console](https://console.aws.amazon.com/end-user-messaging/) select **Ohio**.
   Under **Notify → Notify configurations** create a configuration with the approved display name (up to 15
   characters), **Code verification**, and **SMS**. Select **US** as the enabled destination and the approved US/English
   verification template `notify-code-verification-english-004`, the shortest active US English SMS option found.
   AWS fixes the text as `Notify: Your OTP code sent by {{brandName}} is {{code}}.` and fills the Daywagon
   name and generated code. Do not associate a phone
   pool. Record the `arn:aws:sms-voice:us-east-2:…:notify-configuration/notify-…` once status is **Active**.
   [AWS configuration steps](https://docs.aws.amazon.com/end-user-messaging/latest/userguide/nx-notify-get-set-up-create.html)
2. Under **Notify → Code configurations** create a numeric policy with six digits, 10 minutes, and five attempts.
   In the advanced channel settings select the same approved template for the managed Notify route, not an inline
   text body. Record the `arn:aws:end-user-messaging:us-east-2:…:notify-code-configuration/cc-…`. The application explicitly
   supplies those defaults per request as well. On the managed **Testing** screen, choose **Use Notify Configuration**
   (not bring-your-own), select the policy, and verify the API Preview uses the Notify configuration as the
   origination identity. AWS's managed API reference uses the generic `originationIdentity` field; its CLI example
   instead shows a customer-owned phone. Confirm the actual configuration ARN form with the Sandbox API Preview and
   a separately authorized send before activation.
   [AWS policy setup](https://docs.aws.amazon.com/end-user-messaging/latest/userguide/nx-notify-get-set-up-policy.html) ·
   [Managed send](https://docs.aws.amazon.com/end-user-messaging/latest/userguide/nx-features-notify-code-config-send.html)
3. Configure deploy context `notifyConfigurationArn` and `notifyCodePolicyArn` together with the actual
   `siteOrigin`. Both ARNs must be in the deployment account in Ohio. The Lambda receives them as
   `NOTIFY_CONFIGURATION_ARN` and `NOTIFY_CODE_POLICY_ARN`. It calls `SendNotifyCodeVerification` with the
   managed Notify ARN and policy ARN, and `ValidateNotifyCodeVerification` with the same reference and destination.
   The IAM policy allows sending only with those resources. Validate is regional and has no resource scope in AWS's
   authorization reference. The app never falls back to fake with a partial live configuration, and production
   never enables the fake. The default dev deploy stays fake with no live ARN.
   [AWS managed-code IAM](https://docs.aws.amazon.com/service-authorization/latest/reference/list_endusermessaging.html) ·
   [AWS SMS IAM](https://docs.aws.amazon.com/service-authorization/latest/reference/list_pinpoint-sms-voice-v2.html)
4. Before any public rollout, confirm the approved public brand, site origin, Terms/Privacy pages and a monitored
   support method reachable without sign-in. AWS calls for policy links, data rates, frequency, STOP/HELP disclosure
   and consent evidence even for Notify. The website has a support view but its actual public contact still needs
   founder input. With shared AWS-managed senders, carrier STOP responses can be informational and AWS does not offer
   an inbox for replies. Rehearse the actual template/reply behavior and support route, and resolve those details with
   AWS if necessary. Capture final, unfilled versions of the Find Reservation and saved-link sign-in screens as
   consent evidence. No earlier notification checkbox screenshot is applicable.
   [AWS Notify compliance](https://docs.aws.amazon.com/end-user-messaging/latest/userguide/nx-notify-scale-compliance.html) ·
   [Managed sender reply behavior](https://docs.aws.amazon.com/sms-voice/latest/userguide/notify-send-messages.html)

## Rehearsal and cutover

- Local and permitted dev runs can use `FAKE_OTP_ENABLED=true` with the existing store. A passkey-authenticated
  admin can inspect `GET /api/admin/dev/sms-outbox`. Fake codes are randomly generated and only available there for
  10 minutes, with DynamoDB TTL removal afterward. Do not put fake codes in chat, logs or screenshots.
- Use the controlled Sandbox and an agreed test recipient for the first authorized managed send. Verify the console
  API Preview and actual app IAM path end to end, including delivery, wrong/expired code, resend, and one-use
  directory exchange. This has not yet been done. Design approval did not authorize paid sending or provisioning.
- Wait until the phone index is active. New bookings are indexed automatically. Existing bookings missing
  `phoneHash` can still use a saved link, but cannot be discovered by phone until an authorized backfill indexes
  them. Verify there are no affected active bookings or arrange the backfill before the public switch.
- Receipt URLs contain no credentials. A new Checkout receipt is available only in the browser that started it.
  A signed-in customer opening an approved deposit link from the portal can return to the same booking without a
  second code while their session is still valid. Other browser and older proofless returns prompt verified lookup.
  Previously issued raw Stripe URLs are not revoked
  by this change. Review any outstanding links separately. Confirm the hosted Checkout return and balance return
  in the scheduled payment rehearsal. Keep the PR in draft until the exact head passes independent review.
