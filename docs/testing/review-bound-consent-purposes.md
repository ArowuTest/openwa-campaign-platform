# Review-bound consent purpose provisioning

## Scope and design decision

CRV-003/004 and ADM-005, together with UI-CONS-05, require governed purpose and wording management. Existing import and campaign forms already consume a purpose inventory linked to an exact consent review, but that inventory was read-only and new independently approved reviews did not create a selectable purpose.

This change closes the minimum operator-path blocker. The independent reviewer uses the existing consent-review decision action and its existing authorization, maker/checker, version and expiry checks. The PostgreSQL decision statement creates a purpose derived from the persisted approved review and appends the decision audit event with its purposeId in the same transaction. An approval failure never leaves a partially provisioned purpose or audit decision. The creator and submitter cannot approve their own review. No new permission or direct purpose-activation endpoint is introduced.

Each review has an immutable purpose identity. Identical purpose codes/wording may occur in separately reviewed sources or renewed reviews, without moving any historical grant or campaign to a new review. Migration 0104 changes uniqueness only for the review-bound identity and preserves the legacy unbound uniqueness rule. Supersession and revocation retire linked purposes atomically; expired reviews are excluded from active inventory using the actual review expiry. Historical rows remain readable. Existing downstream checks still apply; purpose provisioning is not consent for individual recipients, release authority, or authorization to contact a provider.

## Upgrade safeguards

- Before deployment, inventory existing linked and unlinked purpose records, including review status, organisation, purpose code, wording, and any conflicting pre-linked pending review. Do not rewrite historical purpose IDs or grants.
- Apply migration 0104 through the governed migration runner, with backup, migration rehearsal and approved release. This migration does not backfill approved historical reviews or change their approval status.
- A pre-linked conflicting purpose causes approval to fail atomically; reconcile through a separately reviewed remediation, not by relinking an existing historical purpose. Existing approved reviews with no linked purpose require a governed replacement/review or explicit approved remediation.
- Full purpose administration (configurable channels, policy/expiry rules, catalogue version comparison and retirement decisions) remains a separate ADM-005/UI-CONS-05 closure requirement. No arbitrary scope expansion or global purpose reassignment is accepted.
- Source-scoped import enforcement and existing legacy purpose alignment require separate joined acceptance before production release. Do not assume that a review-bound purpose by itself enforces every source/partner restriction.

## Acceptance

- `TestPostgreSQLReviewApprovalProvisionsImmutablePurpose` covers draft/submission absence, maker denial, exact independent approval projection, audit linkage, stale decisions, separate sources, unchanged-wording renewal, supersession, expiry, revocation, rejection and atomic conflicting-identity failure. The native CI job runs it under the control API database role.
- `TestPostgreSQLReviewedExternalEvidenceUploadMerge` uses the real approved purpose inventory instead of inserting a purpose fixture. The 34-row synthetic CSV validates as 32 valid, one duplicate, one invalid, merges exactly 32 contacts/grants and reconciles. Synthetic actors and simulated scanner are service-level evidence, not browser or production certification.
- Confirm in authenticated isolated UAT: independently approve a submitted review; open Audience imports; select the organisation, exact review and generated purpose. Upload, validate, separately approve and reconcile the supplied synthetic CSV. Verify the same purpose is available to campaign preparation and that retired/expired purposes are not selectable.
