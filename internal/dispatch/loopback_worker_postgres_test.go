package dispatch

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	pgrepo "campaign-platform/internal/persistence/postgres"
	"campaign-platform/internal/sender"
	sharedcrypto "campaign-platform/internal/shared/crypto"
)

// Requires a new, disposable database per invocation. No real transport credentials.
func TestPostgreSQLLoopbackCampaignWorker(t *testing.T) {
	dsn := os.Getenv("POSTGRES_OFFLINE_WORKER_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated worker integration database")
	}
	if !regexp.MustCompile(`^postgres://postgres@127\.0\.0\.1:55893/openwa_positive_[0-9]+[?]sslmode=disable$`).MatchString(dsn) {
		t.Fatal("unexpected worker lab DSN")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	var empty bool
	if err := db.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT FROM campaigns)
 AND NOT EXISTS (SELECT FROM sender_nodes)
 AND NOT EXISTS (SELECT FROM meta_cloud_senders)
 AND NOT EXISTS (SELECT FROM durable_jobs)
 AND NOT EXISTS (SELECT FROM transactional_outbox)`).Scan(&empty); err != nil || !empty {
		t.Fatalf("expected fresh database: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	f := seedEligibilityAt(t, ctx, db, now)
	actorID := f.ActorID
	var poolID, definitionID, nodeID, sessionID, checkerID string
	if err := db.QueryRowContext(ctx, `SELECT gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),gen_random_uuid()`).Scan(&poolID, &definitionID, &nodeID, &sessionID, &checkerID); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	outcome := os.Getenv("OPENWA_QA_GATEWAY_OUTCOME")
	wantStatus, wantCode := "GATEWAY_ACCEPTED", ""
	switch outcome {
	case "", "accepted":
	case "ambiguous":
		wantStatus, wantCode = "UNKNOWN", "GATEWAY_HTTP_503"
	case "rejected":
		wantStatus, wantCode = "FAILED_PERMANENT", "GATEWAY_HTTP_400"
	default:
		t.Fatal("unknown gateway outcome")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		data, err := io.ReadAll(io.LimitReader(r.Body, 65536))
		mac := hmac.New(sha256.New, []byte(testGatewaySecret))
		mac.Write([]byte(signedCommandCanonical(r.Method, r.URL.RequestURI(), r.Header.Get("X-Gateway-Timestamp"), r.Header.Get("X-Gateway-Nonce"), data)))
		var payload map[string]any
		if err != nil ||
			r.Method != "POST" ||
			r.URL.Path != "/v1/messages" ||
			!hmac.Equal([]byte(r.Header.Get("X-Gateway-Signature")), []byte("sha256="+hex.EncodeToString(mac.Sum(nil)))) ||
			json.Unmarshal(data, &payload) != nil ||
			payload["sessionId"] != sessionID ||
			payload["gatewayNodeId"] != nodeID ||
			payload["idempotencyKey"] != f.Recipient.IdempotencyKey ||
			payload["body"] != "final eligibility" ||
			payload["recipientMsisdn"] != "+447700900000" {
			t.Error("unexpected gateway request")
			w.WriteHeader(400)
			return
		}
		if outcome == "ambiguous" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if outcome == "rejected" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"accepted":true,"providerMessageId":"offline-accepted","acceptedAt":"%s"}`, time.Now().UTC().Format(time.RFC3339Nano))
	}))
	defer server.Close()
	must := func(query string, values ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, values...); err != nil {
			t.Fatal(err)
		}
	}
	must(`INSERT INTO gateway_pools(id,name,provider,engine,adapter_version,status,capabilities,minimum_healthy_nodes,version) VALUES($1::uuid,$2,'OPENWA','BAILEYS','0.13.0','ACTIVE','["SEND_TEXT"]'::jsonb,1,1)`, poolID, "node-url-"+poolID)
	must(`INSERT INTO provider_capability_definitions(id,provider,channel,engine,adapter_version,capabilities,status,effective_from,version,created_by,approved_by,reason,created_at,updated_at) VALUES($1::uuid,'OPENWA','WHATSAPP','BAILEYS','0.13.0',ARRAY['SEND_TEXT'],'ACTIVE',$2,1,$3::uuid,$3::uuid,'node url governed definition',$2,$2)`, definitionID, now.Add(-time.Minute), actorID)
	must(`INSERT INTO sender_nodes(id,name,status,gateway_pool_id,internal_url,provider,engine,adapter_version,governance_version,last_heartbeat_at) VALUES($1::uuid,$2,'READY',$3::uuid,$5,'OPENWA','BAILEYS','0.13.0',4,$4)`, nodeID, "node-url-"+nodeID, poolID, now, server.URL)
	must(`INSERT INTO sender_sessions(id,node_id,encrypted_msisdn,masked_msisdn,engine_type,status,gateway_pool_id,governance_version,last_heartbeat_at) VALUES($1::uuid,$2::uuid,decode('00','hex'),'***4242','BAILEYS','READY',$3::uuid,6,$4)`, sessionID, nodeID, poolID, now)
	must(`INSERT INTO sender_session_leases(session_id,worker_node_id,lease_token_hash,version,acquired_at,renewed_at,expires_at) VALUES($1::uuid,$2::uuid,decode(repeat('ab',32),'hex'),8,$3,$3,$4)`, sessionID, nodeID, now, now.Add(10*time.Minute))
	must(`UPDATE sender_nodes SET boot_id='node-url-boot-a' WHERE id=$1::uuid`, nodeID)
	must(`UPDATE sender_session_leases SET lease_token_hash=sha256(convert_to('node-url-boot-a','UTF8')) WHERE session_id=$1::uuid`, sessionID)
	must(`UPDATE sender_sessions SET safe_messages_per_minute=10,safe_daily_capacity=100 WHERE id=$1`, sessionID)
	must(`UPDATE campaigns SET transport_channel='WHATSAPP',transport_provider='OPENWA',transport_engine='BAILEYS',transport_routing_mode='SPECIFIC_SESSION',transport_session_id=$2,gateway_pool_id=$3,gateway_pool_version=1,provider_adapter_version='0.13.0',provider_capability_definition_id=$4,provider_capability_definition_version=1,required_capabilities='["SEND_TEXT"]' WHERE id=$1`, f.CampaignID, sessionID, poolID, definitionID)
	must(`INSERT INTO internal_users(id,email,display_name,status,mfa_required) VALUES($1,'checker@example.invalid','QA checker','DISABLED',true)`, checkerID)
	senderID, makerID := sessionID, actorID
	policies := &sender.PacingAdministration{Store: &pgrepo.PacingPolicyRepository{DB: db}, Clock: func() time.Time { return now }}
	policy, err := policies.CreateDraft(ctx, sender.PacingPolicy{
		Scope: sender.PacingSession, ScopeID: senderID,
		MinimumDelayMS: 0, MaximumDelayMS: 0, JitterMode: sender.JitterNone,
		MaxInFlight: 1, MessagesPerMinute: 1000, HourlyAllowance: 1000, DailyAllowance: 10000,
		MaxActiveCampaigns: 0, BurstSize: 1, Overrides: []sender.MessageTypeOverride{},
	}, makerID, "default one campaign evidence")
	if err != nil {
		t.Fatal(err)
	}
	if policy.MaxActiveCampaigns != sender.DefaultMaxActiveCampaigns {
		t.Fatalf("maxActiveCampaigns=%d want=%d", policy.MaxActiveCampaigns, sender.DefaultMaxActiveCampaigns)
	}
	policy, err = policies.Submit(ctx, policy.ID, policy.Version, makerID, "submit one campaign evidence")
	if err != nil {
		t.Fatal(err)
	}
	policy, err = policies.Decide(ctx, policy.ID, policy.Version, true, checkerID, "approve one campaign evidence")
	if err != nil {
		t.Fatal(err)
	}
	enc, lookup := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	protector, err := sharedcrypto.NewMSISDNProtector(enc, lookup)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := protector.Encrypt("+447700900000")
	if err != nil {
		t.Fatal(err)
	}
	must(`UPDATE contacts SET encrypted_msisdn=$2 WHERE id=$1`, f.ContactID, cipher)
	must(`INSERT INTO transactional_outbox(id,deduplication_key,aggregate_type,aggregate_id,event_type,payload,status,available_at,created_at)
 SELECT gen_random_uuid(),'dispatch:'||idempotency_key,'CAMPAIGN_RECIPIENT',id,'CAMPAIGN_RECIPIENT_AUTHORISED',jsonb_build_object('campaignRecipientId',id,'campaignId',campaign_id,'snapshotId',snapshot_id),'PENDING',now(),now()
 FROM campaign_recipients WHERE id=$1`, f.Recipient.ID)
	cmd := exec.CommandContext(ctx, os.Getenv("OPENWA_QA_WORKER_BINARY"))
	cmd.Env = []string{
		"APP_ENV=development",
		"WORKER_ID=offline-worker",
		"WORKER_HEALTH_ADDR=127.0.0.1:55916",
		"DATABASE_URL=" + dsn + "&options=-crole%3Dcampaign_campaign_worker",
		"MSISDN_ENCRYPTION_KEY_BASE64=" + base64.StdEncoding.EncodeToString(enc),
		"MSISDN_LOOKUP_KEY_BASE64=" + base64.StdEncoding.EncodeToString(lookup),
		"GATEWAY_COMMAND_SECRET=" + testGatewaySecret,
		"MEDIA_DOWNLOAD_SECRET=" + testGatewaySecret,
		"MEDIA_DOWNLOAD_BASE_URL=" + server.URL,
	}
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(output.String())
		}
	}()
	var status, job, code, detail string
	var attempts int
	for i := 0; i < 60; i++ {
		time.Sleep(200 * time.Millisecond)
		err := db.QueryRowContext(ctx, `SELECT r.status,r.attempt_count,coalesce(j.status,''),coalesce(j.last_error_code,r.last_error_code,''),coalesce(j.last_error_detail,r.last_error_detail,'')
 FROM campaign_recipients r LEFT JOIN durable_jobs j ON j.deduplication_key='dispatch:'||r.idempotency_key WHERE r.id=$1`, f.Recipient.ID).Scan(&status, &attempts, &job, &code, &detail)
		if err != nil {
			t.Fatal(err)
		}
		if job == "COMPLETED" || (job == "PENDING" && code != "") {
			break
		}
	}
	if status != wantStatus || code != wantCode || attempts != 1 || job != "COMPLETED" || calls.Load() != 1 {
		t.Fatalf("status=%s attempts=%d job=%s calls=%d code=%s detail=%s", status, attempts, job, calls.Load(), code, detail)
	}
	// Model redelivery after enqueue succeeded but the publisher lost its acknowledgement.
	must(`UPDATE transactional_outbox SET status='PENDING',published_at=NULL,available_at=now() WHERE aggregate_id=$1 AND status='PUBLISHED'`, f.Recipient.ID)
	var published bool
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		if err := db.QueryRowContext(ctx, `SELECT status='PUBLISHED' AND attempt_count>=2 FROM transactional_outbox WHERE aggregate_id=$1`, f.Recipient.ID).Scan(&published); err != nil {
			t.Fatal(err)
		}
		if published {
			break
		}
	}
	var count int
	var reconcile bool
	var providerID string
	if err := db.QueryRowContext(ctx, `SELECT r.status,r.attempt_count,r.reconciliation_required,coalesce(r.provider_message_id,''),(SELECT count(*) FROM durable_jobs WHERE payload->>'campaignRecipientId'=r.id::text) FROM campaign_recipients r WHERE r.id=$1`, f.Recipient.ID).Scan(&status, &attempts, &reconcile, &providerID, &count); err != nil {
		t.Fatal(err)
	}
	if !published ||
		count != 1 ||
		calls.Load() != 1 ||
		status != wantStatus ||
		attempts != 1 ||
		reconcile != (outcome == "ambiguous") ||
		(providerID == "offline-accepted") != (wantStatus == "GATEWAY_ACCEPTED") {
		t.Fatalf("replay: published=%v jobs=%d calls=%d status=%s attempts=%d reconcile=%v", published, count, calls.Load(), status, attempts, reconcile)
	}
	t.Logf("ledger=%s attempts=%d calls=%d reconciliation=%v after outbox replay", status, attempts, calls.Load(), reconcile)
}
