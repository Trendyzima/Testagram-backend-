# Native social-content moderation and pre-publication review

Testagram uses a first-party deterministic text-safety rules engine. It does not call a retired moderation vendor or an external AI moderation endpoint.

## Decision model

- pass: no high-confidence rule matched. The normal post-creation transaction may continue.
- review: one or more risk rules matched. The original text and bounded moderation metadata are stored in the private pre-publication review table; the request returns 202 Accepted. It is not a post and is not eligible for feed, search, notification, media or federation delivery.
- Engine unavailability, invalid input, database failure or review-queue failure is fail-closed. No post is silently published.

The current native-rules-v1 ruleset covers direct threats, explicit self-harm intent, sexual solicitation and exploitation indicators, targeted harassment, selected hate/dehumanization patterns, obvious investment/transfer scams, doxxing phrases and repeated-link spam. It includes a small set of explicit Swahili phrase rules for threats, self-harm, harassment, sexual exploitation, scams and privacy exposure; these are initial coverage, not comprehensive Swahili understanding. Each category carries a deterministic risk score for staff triage. The engine never automatically rejects an account or permanently removes content.

## Human decision controls

The private queue is accessible only to an enabled native staff principal with moderation.manage, a live staff session and a fresh WebAuthn-backed MFA assertion. Reviewers cannot decide their own submissions. Approval creates the canonical post, idempotency record, eligible federation work, consented notifications and decision audit in one PostgreSQL transaction. Rejection leaves the content unpublished. Both outcomes generate a deduplicated author notification in the same transaction.

The Control Room proxies the queue through the native staff session and MFA step-up. The Backend independently revalidates staff authorization and MFA; the browser is not trusted to enforce access. Review-event rows have restricted runtime privileges and database triggers reject UPDATE, DELETE and TRUNCATE. Benign idioms are removed only from the threat-analysis view, so they cannot mask a separate threat in the same submission.

## Known limitations

The private queue uses bounded keyset pagination in stable oldest-first order; author review-status responses and staff queue responses are marked no-store. The authenticated author status response includes the published post ID only after approval and the original requested visibility. Flutter stores that reference in account-scoped secure storage and can resume media attachment to the approved post after the author reselects the files; selected media bytes are never uploaded while the review is pending.

This ruleset is intentionally a conservative first-party baseline, not a general-purpose language model. It is not a guarantee that all harmful content is detected. It currently analyzes text only; it does not inspect image pixels, video frames, audio, multilingual context or sophisticated obfuscation. Some phrases may be ambiguous. A match therefore requests human review instead of imposing an automatic penalty. Rules and test fixtures must be versioned and expanded before broad public launch, with particular attention to broader Swahili and other languages used by Testagram communities.

Do not describe this ruleset as AI moderation or as complete safety coverage. Do not disable the fail-closed behavior when the engine or durable review queue is unavailable.
