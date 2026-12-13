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
	"campaign-platform/internal/consent"
	"campaign-platform/internal/organisation"
	_ "campaign-platform/internal/persistence/database"
	postgresrepo "campaign-platform/internal/persistence/postgres"
	"campaign-platform/internal/security/malware"
	sharedcrypto "campaign-platform/internal/shared/crypto"
	"campaign-platform/internal/storage"
)

// Joined service-level acceptance in a dedicated disposable database. Actors
// are fixtures, not authenticated browser sessions; the review and linked
// purpose are provisioned through the real independent approval service.
func TestPostgreSQLReviewedExternalEvidenceUploadMerge(t *testing.T) {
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
	draft, err := reviewService.Create(ctx, consent.CreateInput{
		OrganisationID: org, Scope: consent.ReviewScopeSource, SourceSystem: "client-secure-export", Name: "Reviewed upload QA", PurposeDescription: "Synthetic notifications", PurposeCode: "QA_PROMO", Channel: "WHATSAPP", ConsentSource: "Synthetic registration", CollectionMethod: "Explicit opt-in", ControllerRole: "Controller", WordingVersion: "v1", ExactConsentWording: "I agree to receive synthetic test notifications.", PrivacyNoticeVersion: "v1", PermittedMessageCategory: "Synthetic notifications", PermittedCountries: []string{"NG"}, PrivacyNoticeReviewed: true, OptOutProcessReviewed: true, SampleRecordsReviewed: true, SampleReviewNotes: "Reviewed synthetic records without identifiers.", ExternalEvidenceReferences: []consent.ExternalEvidenceReference{{Reference: "synthetic-proof.txt", SHA256Checksum: hex.EncodeToString(digest[:])}}, CreatedBy: maker,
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
	if err != nil || len(page.Items) != 1 || page.Items[0].Code != "QA_PROMO" || page.Items[0].WordingVersion != "v1" {
		t.Fatalf("approval did not provision exact selectable purpose: %+v %v", page, err)
	}
	purpose = page.Items[0].ID
	payload, err := os.ReadFile("../../../docs/testing/fixtures/upload-cohorts.csv")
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
	input.OrganisationID, input.ConsentReviewID, input.PurposeID, input.UploadedBy = org, approved.ID, purpose, maker
	input.ClientRequestID = "reviewed-upload-" + org
	input.ExpectedBytes = int64(len(payload))
	input.Mapping = ColumnMapping{MSISDN: "msisdn"}
	// Reject mismatched/missing source before a new upload accepts bytes.
	for _, source := range []string{"other-source", ""} {
		wrong := input
		wrong.SourceSystem = source
		wrong.ClientRequestID += "-wrong-" + source
		if _, _, err := service.Create(ctx, wrong); !errors.Is(err, ErrImportApprovalEvidence) {
			t.Fatalf("out-of-scope upload admitted: %q err=%v", source, err)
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
	for _, source := range []string{"wrong-source", " "} {
		exec("UPDATE consent_reviews SET source_system=$2 WHERE id=$1::uuid", approved.ID, source)
		if _, err = imports.Approve(ctx, batch.ID, checker, batch.Version); !errors.Is(err, ErrImportApprovalEvidence) {
			t.Fatalf("scope mismatch approved: %v", err)
		}
		exec("UPDATE consent_reviews SET source_system='client-secure-export' WHERE id=$1::uuid", approved.ID)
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
	batch, err = imports.Approve(ctx, batch.ID, checker, batch.Version)
	if err != nil || batch.ApprovedBy != checker {
		t.Fatalf("import approval err=%v", err)
	}
	merger := &PostgreSQLMergeRepository{DB: db}
	mergeAt := now.Add(5 * time.Minute)
	exec("UPDATE consent_reviews SET source_system='wrong-source' WHERE id=$1::uuid", approved.ID)
	if _, err = merger.Merge(ctx, batch.ID, mergeAt); !errors.Is(err, ErrConsentBasis) {
		t.Fatalf("out-of-scope merge admitted: %v", err)
	}
	exec("UPDATE consent_reviews SET source_system='client-secure-export' WHERE id=$1::uuid", approved.ID)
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
	union := map[string]bool{}
	sizes := []int{}
	for i := 1; i <= 2; i++ {
		part, again := readGroup(i, 2), readGroup(i, 2)
		if len(part) == 0 || len(part) != len(again) {
			t.Fatal("empty or unstable cohort")
		}
		sizes = append(sizes, len(part))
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
	replay, err = merger.Merge(ctx, batch.ID, mergeAt)
	if err != nil || replay != result {
		t.Fatalf("historical merge replay after revocation changed: %+v %v", replay, err)
	}
	t.Log("34 source rows; 32 valid; 1 duplicate; 1 invalid; 32 unique contacts and consent grants; reconciled; no provider")
}
