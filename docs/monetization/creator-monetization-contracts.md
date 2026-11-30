# Creator monetization contracts

## Creator subscriptions

- A creator can publish or pause one KES monthly plan with `testagram.creator.subscription.plan.set`.
- Clients read a plan with `testagram.creator.subscription.plan.get` and purchase it with `testagram.creator.subscription.subscribe` using a wallet idempotency key.
- A successful purchase debits the subscriber wallet, credits the creator wallet, writes both wallet ledger entries, records a creator revenue entry and grants a one-month subscription period in one database transaction.
- Repeated requests with the same idempotency key reconcile the original transfer and subscription rather than charging twice.
- `testagram.creator.subscription.has_access` is the canonical time-bounded entitlement check. `testagram.creator.subscription.list` and `testagram.creator.subscription.subscribers.list` expose subscriber and creator views.
- `testagram.creator.subscription.cancel` cancels immediately. There is no automatic renewal or prorated refund in this first contract; a creator/subscriber must make a new explicit purchase after expiry/cancellation.

## Creator revenue and payouts

- `creator_revenue_ledger` records tips, Audio Space Super Chats and creator subscriptions. Existing tip/Super Chat transfers are backfilled by the migration.
- Current wallet transfers credit the creator the full transfer amount; the revenue ledger records gross=net and a zero platform fee. A platform commission must not be introduced without an explicit fee policy.
- `testagram.creator.revenue.summary` reports lifetime gross, platform fees and net ledger totals.
- `testagram.creator.payout.account.set` stores a Kenyan M-Pesa destination encrypted with AES-256-GCM. The 32-byte key is `TESTAGRAM_PAYOUT_ENCRYPTION_KEY`; it is Backend-only, and the phone number is bound to the creator ID as AEAD associated data. A keyed fingerprint prevents duplicate accounts without storing a plaintext phone number.
- Payout accounts begin `pending`. A creator cannot request a payout until the account is independently verified. `testagram.creator.payout.request` reserves funds against the wallet's `reserved_balance`; ordinary transfers and spending can use only `balance - reserved_balance`.
- `testagram.creator.payout.list` returns the request state. This contract does not send M-Pesa B2C money or mark a request paid. Provider settlement, operator dual-control and account verification remain separate release work; the API returns `manual_review_required` and fails closed before reservation if the account is not verified.

## Advertising campaigns

- Advertisers create drafts with `testagram.ads.campaign.create`; creative and destination URLs must be HTTPS, placements are allow-listed, and budgets/bids are KES.
- `testagram.ads.campaign.submit` reserves the full campaign budget in the advertiser wallet and moves the campaign to `pending_review`.
- `testagram.ads.campaign.cancel` releases a draft or pending-review reservation. `testagram.ads.campaign.list` returns the advertiser's campaigns.
- Campaign responses deliberately return `delivery_enabled=false`. The ad-serving selector, staff review/approval UI, signed impression/click event tokens, spend settlement and publisher revenue-share allocation are not implemented by this contract and must not be advertised as live.

## Migration and operations

- Fresh database initialization mounts `068_creator_monetization_contracts.sql`.
- Existing databases must use `bash deploy/self-hosted/apply-monetization-migration.sh` with `CONFIRM_MONETIZATION_MIGRATION=APPLY-CREATOR-MONETIZATION-20261130`. The script creates and checks an off-container custom-format backup before applying the migration.
- Set `TESTAGRAM_PAYOUT_ENCRYPTION_KEY` to a securely generated 64-character hex value before enabling payout-account registration. Do not reuse push-token, JWT, TURN or other encryption keys. Key rotation requires a separate re-encryption migration.
