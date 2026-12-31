# Source-scoped import authority and joined cohort acceptance

The PostgreSQL repositories enforce the same persisted consent basis on new upload session creation, finalised import creation, independent import approval and canonical merge. The organisation must be active, the review approved and strictly unexpired, the purpose active and linked to the exact review and organisation, and channel and wording must agree with both review and purpose. A nonblank review purpose code must match the purpose; legacy reviews without a purpose code retain existing compatibility. A SOURCE review requires a nonblank reviewed source system matching the import source system (whitespace trimmed, case-sensitive). An organisation-scoped review continues to use the existing organisation authority.

No new purpose, grant or recipient is created by a historical exact replay. A previously completed merge can return its committed result even after review revocation retires the purpose. A new merge still requires current authority. A resumed previously admitted upload can hold quarantined bytes, but finalised import creation checks current authority before creating a new import; this change does not revoke already issued object-store targets or stop every in-flight byte transfer.

CRV-004 remains partial. Campaign approvals and dispatch check the linked purpose, wording and review. Dispatch also checks restricted countries against the stored contact country, campaign scope and completed source import evidence. A partner listing does not authorise another organisation to use the review. Campaigns have no separate partner identity for evaluating delegated use.

## Evidence

The optional joined test in `internal/audience/importer/reviewed_external_upload_postgres_integration_test.go` uses the dedicated loopback migrated QA database and the existing 34-row synthetic CSV fixture. It demonstrates denial of mismatched and missing source at new session creation, denial of inconsistent review/source or purpose and expiry boundary at approval, refusal of inconsistent scope/evidence at merge, 32 valid contacts and grants, reconciliation, and two disjoint stable groups compiled from the same import. Group sizes vary with the generated contact identities; their union must equal all 32 eligible contacts, with no overlap. It then withdraws the review and reads the historical merge result without creating new grants. The regression uses isolated fault injection, synthetic service actors and a simulated clean scanner unless the dedicated real-engine test environment is explicitly configured.

## Campaign release and offline dispatch

Run `TestPostgreSQLReviewedExternalEvidenceUploadMerge` with `POSTGRES_REVIEWED_UPLOAD_DATABASE_URL` pointing to the isolated migrated database `openwa_reviewed_upload_20261213` on 127.0.0.1 port 55893. Keep external workers disconnected. Use a separate database for dispatch tests that install their own active provider definitions.

The test assigns GB to the synthetic upload and permits GB on the review. This exercises an import default that differs from the worker default of NG. An explicit CSV country takes precedence, then the stored upload default, then the worker fallback. A country field does not verify residence.

Each campaign freezes its own members and passes independent message, commercial and final approval. The test rejects self-approval and excess entitlement. It releases the same snapshot twice and checks that the second release adds no recipients or outbox rows. Each outbox event is published twice to an in-memory queue and each job is handled twice. The PostgreSQL ledger must show 30 single acceptances across both campaigns. One recipient per campaign waits until the consent review is revoked. Both must record CONSENT_REVIEW_INVALID with zero attempts.

Routing, capacity, controlled test evidence, payment, message transport and gateway responses are synthetic. The pilot admission evaluator, publisher, handler, final eligibility query and delivery ledger run locally. The test leases only its own outbox records. It does not exercise a live queue worker, authenticated browser roles, official malware signatures or a real provider.

## Campaign worker and loopback gateway

Run `sh scripts/test-loopback-campaign-worker.sh` on the isolated PostgreSQL 17 lab at 127.0.0.1 port 55893. The script builds the worker, creates and migrates one disposable database per case, then removes each database. Migration 0106 and the service role bootstrap give the campaign worker read access to sender pacing policies.

This separate test starts with a synthetic queued recipient on a specific session. It runs the campaign worker under its database role, checks a signed request at a loopback HTTP gateway, and republishes the outbox event. Each case must retain one durable job, one submission attempt and one HTTP request. Acceptance records GATEWAY_ACCEPTED. HTTP 400 records FAILED_PERMANENT. HTTP 503 records UNKNOWN and requires reconciliation. The test does not connect to a messaging provider or exercise authenticated operator approval.

## QA organisation import

Use only synthetic data in the isolated local lab. The fixture at docs/testing/fixtures/qa-ng-upload.csv contains 34 data rows with mobile and country headers. It includes one duplicate in international format and one invalid entry. Never use it with a live sender.

For the browser test, sign in as a separate CAMPAIGN_OPERATOR, select the approved organisation review and its active QA_PROMO purpose, then select Nigeria. The consent wording is QA-v1 and the independent upload template version is v1. Map mobile to MSISDN and country to country. Expect 32 valid rows. The uploader cannot approve their own batch. Use an independent operator with audience.approve to open the batch under Recent imports, check totals, approve the merge and reconcile.

TestPostgreSQLOrganisationUploadExcludesWithdrawnAndSuppressed uses the same isolated database guard as the source-scoped test. It adds one withdrawal and one global suppression after reconciliation. Replaying the merge must leave exactly 30 eligible contacts, excluding both affected identities. This test does not schedule a campaign. Scanner results from the local marker database do not demonstrate production malware coverage.
