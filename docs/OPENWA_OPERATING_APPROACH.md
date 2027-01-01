# OpenWA internal broadcast workflow

Owner decision reaffirmed 31 December 2026. This is the acceptance standard for routine internal campaigns. Older instructions requiring multiple reviewers describe legacy behaviour. This decision supersedes them for this workflow. Revisit only on an explicit change from the owner.

## Operator journey

One authorised operator can complete a campaign without handing it to another user.

1. Select the client organisation. Record or reuse the offline verification of the client, list source, consent and intended use. Retain the evidence reference, reviewer, date, scope and validity. No second online compliance decision.
2. Upload CSV or XLSX. Show transfer, scanning, validation and readiness separately. Review valid, invalid, duplicate and excluded counts. Continue with eligible records without a separate import approver.
3. Default to the entire eligible upload. Optional named splits stay tied to the source and group. Never choose an unrelated campaign implicitly.
4. Compose text or supported media with captions, preview the exact content and choose one sender or pool.
5. Review organisation, audience, exclusions, sender, content and timing together. Explicitly confirm once to send or schedule. No separate message, commercial or release reviewer in the standard flow.
6. Report acceptance, delivery, reads, failures and exclusions separately. Export a client-safe report. An unknown outcome needs reconciliation before retry.

## Required controls and acceptance

Keep authentication, authorisation, organisation boundaries, audit, scanning, deduplication, consent scope and expiry, revocation, STOP, suppression, pacing, limits and safe retries. Recheck eligibility at dispatch. Block missing or conflicting evidence with actionable feedback. Material edits invalidate confirmation. Do not fabricate approvals, grant broad privileges, weaken unrelated workflows or introduce a new reviewer role to get past a blocked step.

Prove the journey with a single operator and synthetic data through UI, API, persistence and worker. Test stale or cross-organisation requests, revoked consent, duplicates, replay, invalid files, changed content and ambiguous provider outcomes. Keep the evidence for local tests, QA, deployment and actual delivery distinct. No live sending or device pairing without separate authorisation.

## Working practice

Read this decision and the latest checkpoint before implementation. Trace actual enforced gates across layers. Reproduce defects first. Work in coherent batches, review findings and rerun affected tests plus integration, race and CI checks. Record remaining blockers and exact revisions. A passing legacy test is not evidence that this journey works.
