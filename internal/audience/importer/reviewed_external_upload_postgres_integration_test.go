package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"campaign-platform/internal/audience/cohort"
	f "campaign-platform/internal/audience/filter"
	mat "campaign-platform/internal/audience/materialisation"
	"campaign-platform/internal/campaign"
	"campaign-platform/internal/consent"
	"campaign-platform/internal/organisation"
	_ "campaign-platform/internal/persistence/database"
	postgresrepo "campaign-platform/internal/persistence/postgres"
	"campaign-platform/internal/provider"
	"campaign-platform/internal/security/malware"
	"campaign-platform/internal/segment"
	"campaign-platform/internal/sender"
	sharedcrypto "campaign-platform/internal/shared/crypto"
	"campaign-platform/internal/storage"
)

// Joined service-level acceptance in a dedicated disposable database. Actors
// are fixtures, not authenticated browser sessions; the review and linked
// purpose are provisioned through the real independent approval service.
func TestPostgreSQLReviewedExternalEvidenceUploadMerge(t *testing.T) {
	runReviewedUpload(t, false)
}

func TestPostgreSQLOrganisationUploadExcludesWithdrawnAndSuppressed(t *testing.T) {
	runReviewedUpload(t, true)
}

func runReviewedUpload(t *testing.T, organisationScope bool) {
	t.Helper()
	dsn := os.Getenv("POSTGRES_REVIEWED_UPLOAD_DATABASE_URL")
	if dsn == "" {
		t.Skip("POSTGRES_REVIEWED_UPLOAD_DATABASE_URL is not set")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() != "55893" || u.Path != "/openwa_reviewed_upload_20261213" {
		t.Fatal("requires dedicated loopback reviewed-upload QA database")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var maker, checker, org, purpose string
	if err = db.QueryRowContext(ctx, "SELECT gen_random_uuid()::text,gen_random_uuid()::text,gen_random_uuid()::text").Scan(&maker, &checker, &org); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, actor := range []string{maker, checker} {
		exec("INSERT INTO internal_users(id,email,display_name,status,mfa_required) VALUES($1::uuid,$2,'Reviewed upload QA fixture','DISABLED',false)", actor, "reviewed-upload-"+actor+"@internal.invalid")
	}
	exec("INSERT INTO organisations(id,legal_name,status) VALUES($1::uuid,$2,'ACTIVE')", org, "Reviewed upload QA "+org)
	now := time.Now().UTC().Truncate(time.Second)
	orgs := organisation.NewService(&postgresrepo.OrganisationRepository{DB: db})
	reviewService := consent.NewService(&postgresrepo.ConsentRepository{DB: db}).WithOrganisationReader(orgs)
	digest := sha256.Sum256([]byte("Harmless independently reviewed synthetic consent evidence"))
	scope, source, country, wording, fixture := consent.ReviewScopeSource, "client-secure-export", "GB", "v1", "upload-cohorts.csv"
	if organisationScope {
		scope, source, country, wording, fixture = consent.ReviewScopeOrganisation, "", "NG", "QA-v1", "qa-ng-upload.csv"
	}
	draft, err := reviewService.Create(ctx, consent.CreateInput{
		OrganisationID: org, Scope: scope, SourceSystem: source, Name: "Reviewed upload QA", PurposeDescription: "Synthetic notifications", PurposeCode: "QA_PROMO", Channel: "WHATSAPP", ConsentSource: "Synthetic registration", CollectionMethod: "Explicit opt-in", ControllerRole: "Controller", WordingVersion: wording, ExactConsentWording: "I agree to receive synthetic test notifications.", PrivacyNoticeVersion: "v1", PermittedMessageCategory: "Synthetic notifications", PermittedCountries: []string{country}, PrivacyNoticeReviewed: true, OptOutProcessReviewed: true, SampleRecordsReviewed: true, SampleReviewNotes: "Reviewed synthetic records without identifiers.", ExternalEvidenceReferences: []consent.ExternalEvidenceReference{{Reference: "synthetic-proof.txt", SHA256Checksum: hex.EncodeToString(digest[:])}}, CreatedBy: maker,
	})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := reviewService.Submit(ctx, draft.ID, consent.SubmitInput{ActorID: maker, ExpectedVersion: draft.Version, Reason: "Synthetic evidence ready for independent decision"})
	if err != nil {
		t.Fatal(err)
	}
	expiry := now.Add(24 * time.Hour)
	decision := consent.DecisionInput{ReviewerID: maker, Decision: consent.StatusApproved, ExpectedVersion: pending.Version, ExpiresAt: &expiry, Reason: "Synthetic review decision"}
	if _, err = reviewService.Decide(ctx, pending.ID, decision); !errors.Is(err, consent.ErrIndependentReviewer) {
		t.Fatalf("maker decision not rejected: %v", err)
	}
	decision.ReviewerID = checker
	approved, err := reviewService.Decide(ctx, pending.ID, decision)
	if err != nil || approved.Status != consent.StatusApproved || approved.ReviewedBy != checker {
		t.Fatalf("approval status=%s err=%v", approved.Status, err)
	}
	catalogue := &consent.PurposeService{Repository: &postgresrepo.ConsentPurposeRepository{DB: db}}
	page, err := catalogue.ListPage(ctx, org, approved.ID, true, 10, "")
	if err != nil || len(page.Items) != 1 || page.Items[0].Code != "QA_PROMO" || page.Items[0].WordingVersion != wording {
		t.Fatalf("approval did not provision exact selectable purpose: %+v %v", page, err)
	}
	purpose = page.Items[0].ID
	payload, err := os.ReadFile("../../../docs/testing/fixtures/" + fixture)
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uploads := &PostgreSQLUploadSessionRepository{DB: db}
	service := &UploadSessionService{Repository: uploads, Store: store, PartSize: DefaultUploadPartSize, MaxFileSize: 2 << 30, SessionTTL: 24 * time.Hour, Clock: func() time.Time { return now }}
	input := validUploadSessionInput()
	input.DefaultCountryISO2 = country
	input.WordingVersion = wording
	input.OrganisationID, input.ConsentReviewID, input.PurposeID, input.UploadedBy = org, approved.ID, purpose, maker
	input.ClientRequestID = "reviewed-upload-" + org
	input.ExpectedBytes = int64(len(payload))
	input.Mapping = ColumnMapping{MSISDN: "msisdn"}
	if organisationScope {
		input.Mapping = ColumnMapping{MSISDN: "mobile", Country: "country"}
	} else {
		// Reject mismatched/missing source before a new upload accepts bytes.
		for _, source := range []string{"other-source", ""} {
			wrong := input
			wrong.SourceSystem = source
			wrong.ClientRequestID += "-wrong-" + source
			if _, _, err := service.Create(ctx, wrong); !errors.Is(err, ErrImportApprovalEvidence) {
				t.Fatalf("out-of-scope upload admitted: %q err=%v", source, err)
			}
		}
	}
	session, created, err := service.Create(ctx, input)
	if err != nil || !created {
		t.Fatalf("create=%v err=%v", created, err)
	}
	session, changed, err := service.PutPart(ctx, session.ID, 1, checksumHex(payload), bytes.NewReader(payload))
	if err != nil || !changed {
		t.Fatalf("part=%v err=%v", changed, err)
	}
	session, err = service.Complete(ctx, session.ID, session.Version)
	if err != nil {
		t.Fatal(err)
	}
	var scanner malware.Scanner = &fakeMalwareScanner{result: malware.Result{Clean: true}}
	if address := os.Getenv("OPENWA_QA_CLAMAV_ADDRESS"); address != "" {
		if address != "127.0.0.1:55896" {
			t.Fatal("requires isolated scanner")
		}
		scanner = malware.ClamAVScanner{Address: address, ScanTimeout: 10 * time.Second}
	}
	imports := &ImportService{Repository: &PostgreSQLImportRepository{DB: db}, Organisations: orgs, Clock: func() time.Time { return now.Add(3 * time.Minute) }}
	finaliser := &UploadFinalisationWorker{Repository: uploads, Source: &UploadCompositeSource{Store: store}, Scanner: scanner, Imports: imports, WorkerID: "reviewed-upload-finaliser", LeaseDuration: 5 * time.Minute, ClaimBatch: 1, SourceRetention: 30 * 24 * time.Hour, Clock: imports.Clock}
	count, err := finaliser.Process(ctx)
	if err != nil || count != 1 {
		t.Fatalf("finalisation count=%d err=%v", count, err)
	}
	session, err = uploads.Get(ctx, session.ID)
	if err != nil || session.State != UploadSessionImportCreated {
		t.Fatalf("finalised session=%s err=%v", session.State, err)
	}
	staging := &PostgreSQLStagingRepository{DB: db, WorkerID: "reviewed-upload-validator", LeaseDuration: 5 * time.Minute, Clock: func() time.Time { return now.Add(4 * time.Minute) }}
	work, err := staging.ClaimReady(ctx, 1)
	if err != nil || len(work) != 1 || work[0].ImportID != session.LinkedImportID {
		t.Fatalf("claim count=%d err=%v", len(work), err)
	}
	// Unique deterministic QA-only keys prevent previous fixture runs from sharing contact identities.
	encKey := sha256.Sum256([]byte("qa-encryption:" + org))
	lookupKey := sha256.Sum256([]byte("qa-lookup:" + org))
	protector, err := sharedcrypto.NewMSISDNProtector(encKey[:], lookupKey[:])
	if err != nil {
		t.Fatal(err)
	}
	validator := &ValidationWorker{Staging: staging, Store: store, UploadSessions: uploads, Ingest: &IngestService{Repository: staging, BatchSize: 8}, Options: PreviewOptions{DefaultCountryISO2: "NG", MaxRows: 100, MaxIssues: 100, MaxCandidateSample: 1, Protector: protector}}
	if err = validator.process(ctx, work[0]); err != nil {
		t.Fatal(err)
	}
	batch, err := imports.Get(ctx, session.LinkedImportID)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Status != ImportPreviewReady || batch.UploadedRows != 34 || batch.ValidRows != 32 || batch.DuplicateRows != 1 || batch.InvalidRows != 1 {
		t.Fatalf("unexpected preview status=%s rows=%d valid=%d duplicate=%d invalid=%d", batch.Status, batch.UploadedRows, batch.ValidRows, batch.DuplicateRows, batch.InvalidRows)
	}
	if _, err = imports.Approve(ctx, batch.ID, maker, batch.Version); !errors.Is(err, ErrMakerChecker) {
		t.Fatalf("uploader approval not rejected: %v", err)
	}
	// Isolated fault injection changes the review fixture, not immutable
	// import metadata, to model a stale or inconsistent authority.
	if !organisationScope {
		for _, source := range []string{"wrong-source", " "} {
			exec("UPDATE consent_reviews SET source_system=$2 WHERE id=$1::uuid", approved.ID, source)
			if _, err = imports.Approve(ctx, batch.ID, checker, batch.Version); !errors.Is(err, ErrImportApprovalEvidence) {
				t.Fatalf("scope mismatch approved: %v", err)
			}
			exec("UPDATE consent_reviews SET source_system='client-secure-export' WHERE id=$1::uuid", approved.ID)
		}
	}
	exec("UPDATE consent_reviews SET expires_at=$2 WHERE id=$1::uuid", approved.ID, imports.Clock())
	if _, err = imports.Approve(ctx, batch.ID, checker, batch.Version); !errors.Is(err, ErrImportApprovalEvidence) {
		t.Fatalf("expiry boundary accepted: %v", err)
	}
	exec("UPDATE consent_reviews SET expires_at=$2 WHERE id=$1::uuid", approved.ID, expiry)
	exec("UPDATE consent_purposes SET code='OTHER_PURPOSE' WHERE id=$1::uuid", purpose)
	if _, err = imports.Approve(ctx, batch.ID, checker, batch.Version); !errors.Is(err, ErrImportApprovalEvidence) {
		t.Fatalf("mismatched purpose approved: %v", err)
	}
	exec("UPDATE consent_purposes SET code='QA_PROMO' WHERE id=$1::uuid", purpose)
	actor := checker
	if organisationScope {
		actor = maker
		if _, err = imports.ContinueUpload(ctx, batch.ID, checker, batch.Version); !errors.Is(err, ErrMakerChecker) {
			t.Fatalf("different operator continued upload: %v", err)
		}
		if _, err = imports.ContinueUpload(ctx, batch.ID, maker, batch.Version-1); !errors.Is(err, ErrImportConflict) {
			t.Fatalf("stale version accepted: %v", err)
		}
		batch, err = imports.ContinueUpload(ctx, batch.ID, maker, batch.Version)
	} else {
		batch, err = imports.Approve(ctx, batch.ID, checker, batch.Version)
	}
	if err != nil || batch.ApprovedBy != actor {
		t.Fatalf("import approval err=%v", err)
	}
	merger := &PostgreSQLMergeRepository{DB: db}
	mergeAt := now.Add(5 * time.Minute)
	if !organisationScope {
		exec("UPDATE consent_reviews SET source_system='wrong-source' WHERE id=$1::uuid", approved.ID)
		if _, err = merger.Merge(ctx, batch.ID, mergeAt); !errors.Is(err, ErrConsentBasis) {
			t.Fatalf("out-of-scope merge admitted: %v", err)
		}
		exec("UPDATE consent_reviews SET source_system='client-secure-export' WHERE id=$1::uuid", approved.ID)
	}
	exec("UPDATE consent_purposes SET code='OTHER_PURPOSE' WHERE id=$1::uuid", purpose)
	if _, err = merger.Merge(ctx, batch.ID, mergeAt); !errors.Is(err, ErrConsentBasis) {
		t.Fatalf("mismatched purpose merged: %v", err)
	}
	exec("UPDATE consent_purposes SET code='QA_PROMO' WHERE id=$1::uuid", purpose)
	// Fault injection against the disposable fixture only: malformed or absent
	// evidence and an unsafe uploaded file must not be rescued by external evidence.
	var original string
	if err = db.QueryRowContext(ctx, "SELECT external_evidence_references::text FROM consent_reviews WHERE id=$1::uuid", approved.ID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"[]", "{}", `[{"reference":"missing-checksum"}]`, `[{"reference":"   ","sha256Checksum":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]`} {
		exec("UPDATE consent_reviews SET external_evidence_references=$2::jsonb WHERE id=$1::uuid", approved.ID, bad)
		if _, err = merger.Merge(ctx, batch.ID, mergeAt); !errors.Is(err, ErrConsentBasis) {
			t.Fatalf("invalid evidence permitted: %s err=%v", bad, err)
		}
	}
	exec("UPDATE consent_reviews SET external_evidence_references=$2::jsonb WHERE id=$1::uuid", approved.ID, original)
	exec("INSERT INTO consent_review_evidence(consent_review_id,object_key,sha256_checksum,malware_scan_status) VALUES($1::uuid,'synthetic-unsafe-fixture',$2,'INFECTED')", approved.ID, hex.EncodeToString(digest[:]))
	if _, err = merger.Merge(ctx, batch.ID, mergeAt); !errors.Is(err, ErrConsentBasis) {
		t.Fatalf("unsafe evidence permitted: %v", err)
	}
	exec("DELETE FROM consent_review_evidence WHERE consent_review_id=$1::uuid AND object_key='synthetic-unsafe-fixture'", approved.ID)
	result, err := merger.Merge(ctx, batch.ID, mergeAt)
	if err != nil || result.InsertedContacts != 32 || result.ConsentGrants != 32 || result.SourceLinks != 32 {
		t.Fatalf("external-evidence merge: result=%+v err=%v", result, err)
	}
	replay, err := merger.Merge(ctx, batch.ID, mergeAt)
	if err != nil || replay != result {
		t.Fatalf("merge replay=%+v err=%v", replay, err)
	}
	recon := &ReconciliationService{Imports: imports, Conflicts: &ConflictService{Repository: &PostgreSQLConflictRepository{DB: db}}, Repository: &PostgreSQLReconciliationRepository{DB: db}, Clock: func() time.Time { return mergeAt }}
	record, closed, err := recon.Close(ctx, batch.ID, checker, "Synthetic upload row totals reconciled")
	if err != nil || !closed || !record.Evidence.ReadyForClosure || !record.Evidence.ValidationBalanced || record.Evidence.ValidationAccounted != 34 || record.Evidence.MergeAccounted != 32 {
		t.Fatalf("reconciliation: closed=%v evidence=%+v err=%v", closed, record.Evidence, err)
	}
	recon.Clock = func() time.Time { return mergeAt.Add(time.Minute) }
	same, created, err := recon.Close(ctx, batch.ID, checker, "Synthetic upload row totals reconciled")
	if err != nil || created || same.ID != record.ID {
		t.Fatalf("reconciliation replay created=%v err=%v", created, err)
	}
	// Exercise the actual cohort compiler against the reconciled upload, not
	// separately seeded cohort contacts. Membership is never inferred from
	// preview counts or an artificial equal-sized split.
	reg, err := f.NewRegistry(f.DefaultDefinitions()...)
	if err != nil {
		t.Fatal(err)
	}
	compiler := cohort.NewCompiler(reg)
	eligibility := cohort.EligibilityContext{OrganisationID: org, PurposeID: purpose, Channel: "WHATSAPP", AsOf: mergeAt}
	readGroup := func(part, total int) map[string]bool {
		t.Helper()
		group := f.Group{Join: f.JoinAnd, Rules: []f.Rule{{DefinitionCode: f.ImportCohortCode, Operator: f.OperatorEquals, Values: []any{fmt.Sprintf("%s/%d/%d", batch.ID, part, total)}}}}
		query, err := compiler.Compile(group, eligibility)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.QueryContext(ctx, query.SQL, query.Args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		members := map[string]bool{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			if members[id] {
				t.Fatal("duplicate member")
			}
			members[id] = true
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		return members
	}
	all := readGroup(1, 1)
	if len(all) != 32 {
		t.Fatalf("eligible=%d want=32", len(all))
	}
	if organisationScope {
		ledger := consent.NewLedgerService(&postgresrepo.ConsentLedgerRepository{DB: db})
		var grant, withdrawn, blocked string
		var version int64
		if err = db.QueryRowContext(ctx, "SELECT id::text,contact_id::text,version FROM consent_grants WHERE source_import_id=$1::uuid ORDER BY id LIMIT 1", batch.ID).Scan(&grant, &withdrawn, &version); err != nil {
			t.Fatal(err)
		}
		if err = db.QueryRowContext(ctx, "SELECT contact_id::text FROM consent_grants WHERE source_import_id=$1::uuid AND contact_id<>$2::uuid ORDER BY id LIMIT 1", batch.ID, withdrawn).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if !all[withdrawn] || !all[blocked] {
			t.Fatal("missing eligible control contacts")
		}
		if _, err = ledger.Withdraw(ctx, grant, consent.WithdrawInput{ActorID: checker, ExpectedVersion: version, Reason: "QA opt-out", SourceReference: "qa-opt-out"}); err != nil {
			t.Fatal(err)
		}
		if _, created, err := ledger.CreateSuppression(ctx, consent.SuppressionInput{ContactID: blocked, Scope: consent.SuppressionGlobal, Reason: "Synthetic global suppression", CreatedBy: checker, ClientRequestID: "qa-" + batch.ID, SourceReference: "qa-block"}); err != nil || !created {
			t.Fatalf("suppression: %v", err)
		}
		if _, err = merger.Merge(ctx, batch.ID, mergeAt); err != nil {
			t.Fatal(err)
		}
		eligible := readGroup(1, 1)
		if len(eligible) != 30 || eligible[withdrawn] || eligible[blocked] {
			t.Fatalf("eligible=%d, withdrawal or suppression was lost", len(eligible))
		}
		for id := range eligible {
			if !all[id] {
				t.Fatal("unrelated contact entered audience")
			}
		}
		t.Log("NG upload: 34 rows, 32 valid, 1 duplicate, 1 invalid, 32 reconciled, 30 eligible after withdrawal and global suppression with merge replay")
		return
	}
	union := map[string]bool{}
	sizes := []int{}
	exec(`INSERT INTO organisation_policy_versions(id,organisation_id,allowed_purpose_ids,prohibited_purpose_ids,frequency_caps,contact_retention_days,campaign_retention_days,status,effective_from,version,created_by,submitted_by,approved_by,reason,created_at,updated_at) VALUES(gen_random_uuid(),$1::uuid,jsonb_build_array($2::text),jsonb_build_array(),jsonb_build_array(),365,365,'ACTIVE',$3,1,$4::uuid,$4::uuid,$5::uuid,'Synthetic test policy',$3,$3)`, org, purpose, now.Add(-time.Hour), maker, checker)
	var pool string
	if err := db.QueryRowContext(ctx, `INSERT INTO sender_pools(name,organisation_id,status,max_messages_per_minute,daily_capacity) VALUES($1,$2,'ACTIVE',1,100) RETURNING id::text`, "Offline QA "+org, org).Scan(&pool); err != nil {
		t.Fatal(err)
	}
	var deferredChecks []func()
	snapshots := map[string]bool{}
	exec(`INSERT INTO gateway_pools(id,name,provider,engine,adapter_version,status,capabilities,minimum_healthy_nodes,version) VALUES($1::uuid,$2,'OPENWA','BAILEYS','0.13.0','ACTIVE','["SEND_TEXT"]'::jsonb,1,1)`, pool, "qa-gateway-"+pool)
	exec(`INSERT INTO provider_capability_definitions(id,provider,channel,engine,adapter_version,capabilities,status,effective_from,version,created_by,approved_by,reason,created_at,updated_at) SELECT gen_random_uuid(),'OPENWA','WHATSAPP','BAILEYS','0.13.0',ARRAY['SEND_TEXT'],'ACTIVE',$1,1,$2::uuid,$3::uuid,'offline QA only',$1,$1 WHERE NOT EXISTS (SELECT 1 FROM provider_capability_definitions WHERE provider='OPENWA' AND engine='BAILEYS' AND status='ACTIVE')`, now.Add(-time.Hour), maker, checker)
	for i := 1; i <= 2; i++ {
		part, again := readGroup(i, 2), readGroup(i, 2)
		if len(part) == 0 || len(part) != len(again) {
			t.Fatal("empty or unstable cohort")
		}
		sizes = append(sizes, len(part))
		group := f.Group{Join: f.JoinAnd, Rules: []f.Rule{{DefinitionCode: f.ImportCohortCode, Operator: f.OperatorEquals, Values: []any{fmt.Sprintf("%s/%d/2", batch.ID, i)}}}}
		snapshot, afterRevoke := freezeReviewedGroup(t, ctx, db, cohort.NewExecutionService(compiler, &cohort.PostgreSQLQueryRepository{DB: db}), eligibility, group, part, approved.ID, maker, checker, pool, i)
		deferredChecks = append(deferredChecks, afterRevoke)
		if snapshots[snapshot] {
			t.Fatal("shared snapshot")
		}
		snapshots[snapshot] = true
		for id := range part {
			if !all[id] || !again[id] || union[id] {
				t.Fatal("overlapping, foreign or unstable membership")
			}
			union[id] = true
		}
	}
	if len(union) != len(all) {
		t.Fatal("cohort partition lost eligible contacts")
	}
	t.Logf("Reconciled import: two stable disjoint cohorts (%d + %d = 32)", sizes[0], sizes[1])
	revoked, err := reviewService.Revoke(ctx, approved.ID, consent.RevokeInput{ActorID: checker, ExpectedVersion: approved.Version, Reason: "Synthetic authority withdrawn after merge"})
	if err != nil || revoked.Status != consent.StatusRevoked {
		t.Fatalf("revoke=%v", err)
	}
	for _, check := range deferredChecks {
		check()
	}
	replay, err = merger.Merge(ctx, batch.ID, mergeAt)
	if err != nil || replay != result {
		t.Fatalf("historical merge replay after revocation changed: %+v %v", replay, err)
	}
	t.Log("34 source rows; 32 valid; 1 duplicate; 1 invalid; 32 unique contacts and consent grants; reconciled; no provider")
}

func freezeReviewedGroup(t *testing.T, ctx context.Context, db *sql.DB, execution *cohort.ExecutionService, eligibility cohort.EligibilityContext, group f.Group, want map[string]bool, review, maker, checker, pool string, part int) (string, func()) {
	t.Helper()
	policies := &organisation.PolicyAdministration{Store: &postgresrepo.OrganisationPolicyRepository{DB: db}}
	reviews := consent.NewService(&postgresrepo.ConsentRepository{DB: db})
	service := campaign.NewService(&postgresrepo.CampaignRepository{DB: db}).WithOrganisationReader(organisation.NewService(&postgresrepo.OrganisationRepository{DB: db})).WithOrganisationPolicies(policies).WithConsentReviews(reviews).WithConsentReviewReader(reviews).WithConsentPurposeReader(&consent.PurposeService{Repository: &postgresrepo.ConsentPurposeRepository{DB: db}}).WithProviderCapabilities(&provider.Service{Store: &provider.PostgreSQLStore{DB: db}}).WithGatewayPools(&sender.GatewayPoolService{Store: &sender.PostgreSQLGovernanceStore{DB: db}})
	start := eligibility.AsOf
	deadline := start.Add(time.Hour)
	draft, err := service.Create(ctx, campaign.CreateInput{RequestedStartAt: &start, CompletionDeadlineAt: &deadline, OrganisationID: eligibility.OrganisationID, Name: fmt.Sprintf("QA cohort %d", part), PurposeID: eligibility.PurposeID, ConsentReviewID: review, MaximumUniqueRecipients: int64(len(want)), CreatedBy: maker, Timezone: "UTC", Transport: campaign.TransportSelection{Channel: "WHATSAPP", Provider: "OPENWA", Engine: "BAILEYS", RoutingMode: "SENDER_POOL", GatewayPoolID: pool, SenderPoolID: pool, AdapterVersion: "0.13.0", RequiredCapabilities: []string{"SEND_TEXT"}, FallbackMode: "NONE", RoutingPolicyVersion: "r1", CapacityEvidenceVersion: "c1"}})
	if err != nil {
		t.Fatal(err)
	}
	resolver := &mat.GovernanceEvidenceResolver{Evidence: &cohort.GovernanceEvidenceResolver{Purposes: &consent.PurposeService{Repository: &postgresrepo.ConsentPurposeRepository{DB: db}}, Reviews: reviews, Policies: policies}}
	transition := func(input campaign.TransitionInput) {
		t.Helper()
		input.ExpectedVersion = draft.Version
		input.Reason = "Offline reviewed audience acceptance"
		draft, err = service.Transition(ctx, draft.ID, input)
		if err != nil {
			t.Fatalf("%s: %v", input.Action, err)
		}
	}
	transition(campaign.TransitionInput{Action: campaign.ActionSubmitConsentReview, ActorID: maker})
	transition(campaign.TransitionInput{Action: campaign.ActionApproveConsent, ActorID: checker})
	transition(campaign.TransitionInput{Action: campaign.ActionStartAudienceBuild, ActorID: maker})
	basis, config, err := resolver.ResolveMaterialisationEvidence(ctx, mat.MaterialisationJob{Eligibility: eligibility, CampaignID: draft.ID})
	if err != nil {
		t.Fatal(err)
	}
	repo := &mat.PostgreSQLRepository{DB: db}
	clock := func() time.Time { return eligibility.AsOf }
	scheduler := &mat.MaterialisationService{Repository: repo, Clock: clock}
	job, err := scheduler.Schedule(ctx, mat.ScheduleMaterialisation{CampaignID: draft.ID, Definition: group, DefinitionVersion: 1, Eligibility: eligibility, ConsentPolicyVersion: basis, ConfigurationVersion: config, RequestedBy: maker, ExpectedCount: int64(len(want))})
	if err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithTimeout(ctx, 10*time.Second)
	worker := &mat.MaterialisationWorker{Repository: repo, Cohorts: execution, Snapshots: &segment.PostgreSQLStore{DB: db}, Evidence: resolver, WorkerID: "reviewed-upload-qa", BatchSize: 5, ClaimBatch: 1, PollInterval: 10 * time.Millisecond, Clock: clock, MaxAttempts: 1, OnError: func(_ mat.MaterialisationJob, e error) {
		if run.Err() == nil || !errors.Is(e, context.Canceled) {
			t.Errorf("worker: %v", e)
		}
	}}
	done := make(chan error, 1)
	go func() { done <- worker.Run(run) }()
	defer func() { cancel(); <-done }()
	for job.Status != mat.MaterialisationCompleted {
		select {
		case <-run.Done():
			t.Fatalf("snapshot timeout: %s", job.Status)
		case <-time.After(15 * time.Millisecond):
		}
		job, err = repo.Get(ctx, job.ID)
		if err != nil || job.Status == mat.MaterialisationFailed {
			t.Fatalf("snapshot %s: %v", job.Status, err)
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT m.contact_id FROM audience_snapshot_members m JOIN audience_snapshots s ON s.id=m.snapshot_id JOIN campaigns c ON c.id=s.campaign_id WHERE s.id=$1 AND c.id=$2 AND c.consent_review_id=$3 AND c.purpose_id=$4 AND s.eligible_count=$5 AND s.consent_policy_version=$6`, job.SnapshotID, draft.ID, review, eligibility.PurposeID, len(want), basis)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if !want[id] || seen[id] {
			t.Fatal("foreign or duplicate snapshot member")
		}
		seen[id] = true
	}
	if rows.Err() != nil || len(seen) != len(want) {
		t.Fatalf("snapshot matched %d/%d: %v", len(seen), len(want), rows.Err())
	}
	t.Logf("Draft %d frozen with %d verified members", part, len(seen))
	var hash string
	if err := db.QueryRowContext(ctx, `SELECT snapshot_hash FROM audience_snapshots WHERE id=$1 AND campaign_id=$2`, job.SnapshotID, draft.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	transition(campaign.TransitionInput{Action: campaign.ActionValidateAudience, ActorID: checker, AudienceSnapshotID: job.SnapshotID, AudienceSnapshotHash: hash, EligibleAudienceCount: int64(len(seen))})
	if draft.Status != campaign.StatusAudienceValidated || draft.AudienceSnapshotID != job.SnapshotID {
		t.Fatal("snapshot binding failed")
	}
	approveReviewedCampaign(t, ctx, db, service, &draft, maker, checker, transition)
	return job.SnapshotID, simulateReviewedDispatch(t, ctx, db, service, draft, seen)
}
