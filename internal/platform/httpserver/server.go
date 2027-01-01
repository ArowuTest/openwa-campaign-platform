package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"campaign-platform/internal/audience/cohort"
	"campaign-platform/internal/audience/contactlife"
	audiencefilter "campaign-platform/internal/audience/filter"
	"campaign-platform/internal/audience/importer"
	"campaign-platform/internal/audience/materialisation"
	"campaign-platform/internal/campaign"
	"campaign-platform/internal/campaignpreparation"
	"campaign-platform/internal/campaignworkspace"
	"campaign-platform/internal/commercial"
	"campaign-platform/internal/consent"
	"campaign-platform/internal/delivery"
	"campaign-platform/internal/execution"
	"campaign-platform/internal/gateway"
	"campaign-platform/internal/geography"
	"campaign-platform/internal/identity"
	"campaign-platform/internal/inbound"
	"campaign-platform/internal/jobs"
	"campaign-platform/internal/message"
	"campaign-platform/internal/metacloud"
	"campaign-platform/internal/operations"
	"campaign-platform/internal/orchestration"
	"campaign-platform/internal/organisation"
	"campaign-platform/internal/platformpolicy"
	"campaign-platform/internal/privacy"
	"campaign-platform/internal/provider"
	"campaign-platform/internal/retention"
	"campaign-platform/internal/segment"
	"campaign-platform/internal/sender"
	sharedcrypto "campaign-platform/internal/shared/crypto"
	"campaign-platform/internal/shared/httpx"
	"campaign-platform/internal/shared/id"
	"campaign-platform/internal/storage"
	"campaign-platform/internal/testmessage"
)

type ReadinessCheck struct {
	Name  string
	Check func(context.Context) error
}

type Dependencies struct {
	Registry                       *audiencefilter.Registry
	FilterDefinitions              *audiencefilter.AdministrationService
	Compiler                       *cohort.Compiler
	Cohorts                        *cohort.ExecutionService
	CohortEstimates                *cohort.EstimateService
	Organisations                  *organisation.Service
	OrganisationPolicies           *organisation.PolicyAdministration
	ConsentReviews                 *consent.Service
	ConsentPurposes                *consent.PurposeService
	ConsentLedger                  *consent.LedgerService
	OptOutProcessor                *consent.OptOutProcessor
	OptOutPolicies                 *consent.OptOutPolicyAdministration
	InboundReplies                 *inbound.Service
	InboundRetentionPolicies       *inbound.RetentionPolicyAdministration
	InboundRotation                *inbound.RotationService
	Campaigns                      *campaign.Service
	CampaignPreparation            *campaignpreparation.Service
	CampaignWorkspace              *campaignworkspace.Service
	Commercial                     *commercial.Service
	Geography                      *geography.Catalogue
	MaxImportPreviewRows           int
	Identity                       *identity.Service
	IdentityAdministration         *identity.AdministrationService
	SecureCookies                  bool
	Environment                    string
	Classification                 string
	MSISDNProtector                *sharedcrypto.MSISDNProtector
	Messages                       *message.Service
	TestMessages                   *testmessage.Service
	Snapshots                      *segment.Service
	SegmentDefinitions             *segment.DefinitionService
	AudienceMaterialisations       *materialisation.MaterialisationService
	Releases                       *orchestration.ReleaseService
	SenderGovernance               *sender.GovernanceService
	SenderSessionProxies           *sender.SessionProxyAdministration
	GatewayPools                   *sender.GatewayPoolAdministration
	GatewayRuntime                 *sender.RuntimeRegistrationService
	SenderSessionHeartbeat         *sender.SessionHeartbeatService
	SenderSessionLifecycle         *sender.SessionLifecycleService
	PacingPolicies                 *sender.PacingAdministration
	ProviderCapabilities           *provider.Service
	Configurations                 *platformpolicy.ConfigurationAdministration
	Maintenance                    *platformpolicy.MaintenanceAdministration
	Retention                      *retention.Administration
	AlertPolicies                  *operations.AlertAdministration
	AlertEvaluator                 *operations.AlertEvaluator
	DeliveryMetrics                *delivery.MetricsService
	Execution                      *execution.Coordinator
	RoutingPlans                   *execution.RoutingAdministration
	ShardReallocations             *execution.ReallocationAdministration
	JobOperations                  *jobs.AdministrationService
	Operations                     *operations.Service
	PrivacyCases                   *privacy.Service
	AudienceImports                *importer.ImportService
	ContactLifecycle               *contactlife.Service
	AudienceImportMappings         *importer.MappingAdministration
	AudienceImportRollback         *importer.RollbackService
	AudienceImportIssues           *importer.IssueExportService
	AudienceConflicts              *importer.ConflictService
	AudienceReconciliation         *importer.ReconciliationService
	AudienceSourceTrust            *importer.SourceTrustService
	AudienceImportIntake           *importer.IntakeService
	AudienceUploadSessions         *importer.UploadSessionService
	MaxImportFileBytes             int64
	DeliveryEvents                 *delivery.Service
	UnmatchedDeliveryEvents        delivery.UnmatchedEventStore
	MetaCredentials                metacloud.CredentialResolver
	MetaSenders                    *metacloud.Service
	MetaTemplates                  *metacloud.TemplateService
	MetaVerifier                   MetaSenderVerifier
	MetaWebhookSenders             MetaWebhookSenderResolver
	MetaWebhookDeliveries          MetaWebhookDeliveryResolver
	MetaConversationWindows        MetaConversationWindowStore
	MetaConversationWindow         time.Duration
	MetaWebhookMaxBody             int64
	GatewayCallbackSecret          []byte
	GatewayCallbackPreviousSecrets [][]byte
	GatewayCallbackMaxSkew         time.Duration
	GatewayCallbackMaxBody         int64
	MediaObjects                   storage.ObjectStore
	TrustedAssets                  *storage.TrustedAssetService
	MediaDownloadSecret            []byte
	ReadinessChecks                []ReadinessCheck
	NetworkPolicy                  NetworkPolicy
}

type Server struct {
	logger  *slog.Logger
	deps    Dependencies
	started time.Time
}

func New(logger *slog.Logger, deps Dependencies) *Server {
	if deps.MaxImportPreviewRows <= 0 {
		deps.MaxImportPreviewRows = 100_000
	}
	if deps.GatewayCallbackMaxSkew <= 0 {
		deps.GatewayCallbackMaxSkew = 5 * time.Minute
	}
	if deps.GatewayCallbackMaxBody <= 0 {
		deps.GatewayCallbackMaxBody = 1 << 20
	}
	if deps.MetaWebhookMaxBody <= 0 {
		deps.MetaWebhookMaxBody = 1 << 20
	}
	if deps.MaxImportFileBytes <= 0 {
		deps.MaxImportFileBytes = 512 << 20
	}
	return &Server{logger: logger, deps: deps, started: time.Now().UTC()}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("POST /api/v1/auth/login", s.login)
	mux.HandleFunc("POST /api/v1/auth/setup", s.completeSetup)
	mux.HandleFunc("POST /api/v1/internal/gateway/events", s.ingestGatewayEvent)
	mux.HandleFunc("POST /api/v1/internal/gateway/inbound", s.ingestGatewayInboundMessage)
	mux.HandleFunc("GET /api/v1/webhooks/meta/{credentialKey}", s.verifyMetaWebhook)
	mux.HandleFunc("POST /api/v1/webhooks/meta/{credentialKey}", s.ingestMetaWebhook)
	mux.HandleFunc("GET /api/v1/internal/media", s.downloadSignedMedia)
	mux.HandleFunc("POST /api/v1/auth/mfa/verify", s.verifyMFA)
	mux.Handle("POST /api/v1/auth/step-up", s.require("", s.stepUp))
	mux.Handle("GET /api/v1/auth/sessions", s.require("", s.activeSessions))
	mux.Handle("POST /api/v1/auth/sessions/revoke-all", s.require("", s.revokeAllSessions))
	mux.Handle("POST /api/v1/auth/logout", s.require("", s.logout))
	mux.Handle("GET /api/v1/auth/me", s.require("", s.me))
	mux.Handle("GET /api/v1/filter-definitions", s.require("audience.read", s.listFilterDefinitions))
	mux.Handle("POST /api/v1/assets", s.require("", s.uploadTrustedAsset))
	mux.Handle("GET /api/v1/assets/{id}", s.require("", s.getTrustedAsset))
	mux.Handle("POST /api/v1/assets/{id}/revoke", s.require("security.admin", s.revokeTrustedAsset))
	mux.Handle("GET /api/v1/admin/roles", s.require("identity.admin", s.listInternalRoles))
	mux.Handle("GET /api/v1/admin/users", s.require("identity.admin", s.listInternalUsers))
	mux.Handle("POST /api/v1/admin/users", s.require("identity.admin", s.createInternalUser))
	mux.Handle("PUT /api/v1/admin/users/{id}", s.require("identity.admin", s.updateInternalUser))
	mux.Handle("POST /api/v1/admin/users/{id}/reset-credentials", s.require("identity.admin", s.resetInternalUserCredentials))
	mux.Handle("POST /api/v1/admin/users/{id}/unlock", s.require("identity.admin", s.unlockInternalUser))
	mux.Handle("POST /api/v1/admin/users/{id}/revoke-sessions", s.require("identity.admin", s.revokeInternalUserSessions))
	mux.Handle("GET /api/v1/admin/opt-out-policies", s.require("configuration.write", s.listOptOutPolicies))
	mux.Handle("POST /api/v1/admin/opt-out-policies", s.require("configuration.write", s.createOptOutPolicy))
	mux.Handle("POST /api/v1/admin/opt-out-policies/{id}/submit", s.require("configuration.write", s.submitOptOutPolicy))
	mux.Handle("POST /api/v1/admin/opt-out-policies/{id}/decision", s.require("configuration.approve", s.decideOptOutPolicy))
	mux.Handle("GET /api/v1/admin/filter-definitions", s.require("configuration.write", s.listAllFilterDefinitions))
	mux.Handle("POST /api/v1/admin/filter-definitions", s.require("configuration.write", s.createFilterDefinition))
	mux.Handle("PUT /api/v1/admin/filter-definitions/{code}", s.require("configuration.write", s.updateFilterDefinition))
	mux.Handle("POST /api/v1/cohorts/validate", s.require("audience.read", s.validateCohort))
	mux.Handle("POST /api/v1/cohorts/compile", s.require("audience.read", s.compileCohort))
	mux.Handle("POST /api/v1/cohorts/estimate", s.require("audience.read", s.estimateCohort))
	mux.Handle("POST /api/v1/cohort-estimates", s.require("audience.read", s.scheduleCohortEstimate))
	mux.Handle("GET /api/v1/cohort-estimates", s.require("audience.read", s.listCohortEstimates))
	mux.Handle("GET /api/v1/cohort-estimates/{id}", s.require("audience.read", s.getCohortEstimate))
	mux.Handle("GET /api/v1/segments", s.require("audience.read", s.listSegments))
	mux.Handle("POST /api/v1/segments", s.require("audience.write", s.createSegment))
	mux.Handle("GET /api/v1/segments/{id}", s.require("audience.read", s.getSegment))
	mux.Handle("PUT /api/v1/segments/{id}", s.require("audience.write", s.updateSegment))
	mux.Handle("POST /api/v1/segments/{id}/archive", s.require("audience.approve", s.archiveSegment))
	mux.Handle("GET /api/v1/segments/{id}/versions", s.require("audience.read", s.listSegmentVersions))
	mux.Handle("POST /api/v1/segments/{id}/clone", s.require("audience.write", s.cloneSegment))
	mux.Handle("GET /api/v1/segments/{id}/compare", s.require("audience.read", s.compareSegmentVersions))
	mux.Handle("GET /api/v1/geography/countries", s.require("audience.read", s.listCountries))
	mux.Handle("GET /api/v1/geography/areas", s.require("audience.read", s.listAreas))
	mux.Handle("GET /api/v1/organisations", s.require("organisation.read", s.listOrganisations))
	mux.Handle("POST /api/v1/organisations", s.require("organisation.write", s.createOrganisation))
	mux.Handle("GET /api/v1/organisations/{id}", s.require("organisation.read", s.getOrganisation))
	mux.Handle("PUT /api/v1/organisations/{id}", s.require("organisation.write", s.updateOrganisation))
	mux.Handle("POST /api/v1/organisations/{id}/status", s.require("organisation.approve", s.setOrganisationStatus))
	mux.Handle("GET /api/v1/organisations/{id}/events", s.require("organisation.read", s.listOrganisationEvents))
	mux.Handle("GET /api/v1/organisations/{id}/policies", s.require("organisation.read", s.listOrganisationPolicies))
	mux.Handle("POST /api/v1/organisations/{id}/policies", s.require("organisation.write", s.createOrganisationPolicy))
	mux.Handle("POST /api/v1/organisation-policies/{id}/submit", s.require("organisation.write", s.submitOrganisationPolicy))
	mux.Handle("POST /api/v1/organisation-policies/{id}/decision", s.require("organisation.approve", s.decideOrganisationPolicy))
	mux.Handle("GET /api/v1/consent-reviews", s.require("consent.read", s.listConsentReviews))
	mux.Handle("GET /api/v1/consent-purposes", s.require("consent.read", s.listConsentPurposes))
	mux.Handle("POST /api/v1/consent-reviews", s.require("consent.write", s.createConsentReview))
	mux.Handle("GET /api/v1/consent-reviews/{id}", s.require("consent.read", s.getConsentReview))
	mux.Handle("POST /api/v1/consent-reviews/{id}/submit", s.require("consent.write", s.submitConsentReview))
	mux.Handle("POST /api/v1/consent-reviews/{id}/decision", s.require("consent.review", s.decideConsentReview))
	mux.Handle("POST /api/v1/consent-reviews/{id}/revoke", s.require("consent.review", s.revokeConsentReview))
	mux.Handle("POST /api/v1/consent-reviews/{id}/revisions", s.require("consent.write", s.createConsentReviewRevision))
	mux.Handle("POST /api/v1/consent-grants", s.require("consent.write", s.createConsentGrant))
	mux.Handle("POST /api/v1/consent-grants/{id}/withdraw", s.require("consent.write", s.withdrawConsentGrant))
	mux.Handle("POST /api/v1/suppressions", s.require("consent.write", s.createSuppression))
	mux.Handle("POST /api/v1/suppressions/{id}/revoke", s.require("consent.review", s.revokeSuppression))
	mux.Handle("GET /api/v1/inbound-replies", s.require("inbound.read", s.listInboundReplies))
	mux.Handle("GET /api/v1/inbound-replies/{id}/content", s.require("inbound.content.read", s.getInboundReplyContent))
	mux.Handle("POST /api/v1/admin/inbound-replies/retention-sweep", s.require("privacy.admin", s.runInboundReplyRetentionSweep))
	mux.Handle("GET /api/v1/admin/inbound-retention-policies", s.require("configuration.write", s.listInboundRetentionPolicies))
	mux.Handle("POST /api/v1/admin/inbound-retention-policies", s.require("configuration.write", s.createInboundRetentionPolicy))
	mux.Handle("POST /api/v1/admin/inbound-retention-policies/{id}/submit", s.require("configuration.write", s.submitInboundRetentionPolicy))
	mux.Handle("POST /api/v1/admin/inbound-retention-policies/{id}/decision", s.require("configuration.approve", s.decideInboundRetentionPolicy))
	mux.Handle("POST /api/v1/admin/inbound-replies/reencrypt", s.require("security.admin", s.reencryptInboundContent))
	mux.Handle("GET /api/v1/admin/inbound-reencryption-runs", s.require("security.admin", s.listInboundReencryptionRuns))
	mux.Handle("GET /api/v1/admin/inbound-reencryption-runs/{id}", s.require("security.admin", s.getInboundReencryptionRun))
	mux.Handle("POST /api/v1/inbound-replies/{id}/review", s.require("inbound.review", s.reviewInboundReply))
	mux.Handle("POST /api/v1/inbound-replies/{id}/legal-hold", s.require("privacy.admin", s.setInboundReplyLegalHold))
	mux.Handle("GET /api/v1/consent-events", s.require("consent.read", s.listConsentEvents))
	mux.Handle("POST /api/v1/audience-import-upload-sessions", s.require("audience.write", s.createAudienceUploadSession))
	mux.Handle("GET /api/v1/audience-import-upload-sessions/{id}", s.require("audience.read", s.getAudienceUploadSession))
	mux.Handle("POST /api/v1/audience-import-upload-sessions/{id}/parts/{part}/target", s.require("audience.write", s.createAudienceUploadPartTarget))
	mux.Handle("PUT /api/v1/audience-import-upload-sessions/{id}/parts/{part}", s.require("audience.write", s.putAudienceUploadPart))
	mux.Handle("POST /api/v1/audience-import-upload-sessions/{id}/parts/{part}/confirm", s.require("audience.write", s.confirmAudienceUploadPart))
	mux.Handle("POST /api/v1/audience-import-upload-sessions/{id}/complete", s.require("audience.write", s.completeAudienceUploadSession))
	mux.Handle("POST /api/v1/audience-import-upload-sessions/{id}/abort", s.require("audience.write", s.abortAudienceUploadSession))
	mux.Handle("POST /api/v1/audience-imports/preview", s.require("audience.write", s.previewAudienceImport))
	mux.Handle("GET /api/v1/audience-imports", s.require("audience.read", s.listAudienceImports))
	mux.Handle("POST /api/v1/audience-imports", s.require("audience.write", s.intakeAudienceImport))
	mux.Handle("GET /api/v1/audience-imports/{id}", s.require("audience.read", s.getAudienceImport))
	mux.Handle("POST /api/v1/audience-imports/{id}/continue", s.require("audience.write", s.continueAudienceImport))
	mux.Handle("POST /api/v1/audience-imports/{id}/approve", s.require("audience.approve", s.approveAudienceImport))
	mux.Handle("POST /api/v1/audience-imports/{id}/cancel", s.require("audience.write", s.cancelAudienceImport))
	mux.Handle("POST /api/v1/audience-imports/{id}/rollback", s.require("audience.import.rollback", s.rollbackAudienceImport))
	mux.Handle("GET /api/v1/audience-imports/{id}/issues.csv", s.require("audience.read", s.downloadAudienceImportIssues))
	mux.Handle("GET /api/v1/contacts/{id}/lifecycle", s.require("audience.read", s.getContactLifecycle))
	mux.Handle("GET /api/v1/contacts/{id}/lifecycle/events", s.require("audience.read", s.listContactLifecycleEvents))
	mux.Handle("POST /api/v1/contacts/{id}/lifecycle", s.require("audience.contact_status.write", s.transitionContactLifecycle))
	mux.Handle("GET /api/v1/audience-import-templates/{version}", s.require("audience.read", s.downloadAudienceImportTemplate))
	mux.Handle("GET /api/v1/admin/audience-import-mappings", s.require("audience.import_mapping.write", s.listAudienceImportMappings))
	mux.Handle("POST /api/v1/admin/audience-import-mappings", s.require("audience.import_mapping.write", s.createAudienceImportMapping))
	mux.Handle("GET /api/v1/admin/audience-import-mappings/{id}", s.require("audience.import_mapping.write", s.getAudienceImportMapping))
	mux.Handle("GET /api/v1/admin/audience-import-mappings/{id}/events", s.require("audience.import_mapping.write", s.listAudienceImportMappingEvents))
	mux.Handle("POST /api/v1/admin/audience-import-mappings/{id}/submit", s.require("audience.import_mapping.write", s.submitAudienceImportMapping))
	mux.Handle("POST /api/v1/admin/audience-import-mappings/{id}/decision", s.require("audience.import_mapping.approve", s.decideAudienceImportMapping))
	mux.Handle("POST /api/v1/admin/audience-import-mappings/{id}/retire", s.require("audience.import_mapping.approve", s.retireAudienceImportMapping))
	mux.Handle("GET /api/v1/admin/audience-import-mappings/resolve", s.require("audience.import_mapping.write", s.resolveAudienceImportMapping))
	mux.Handle("GET /api/v1/audience-imports/{id}/conflicts", s.require("audience.read", s.listAudienceImportConflicts))
	mux.Handle("GET /api/v1/audience-imports/{id}/reconciliation", s.require("audience.read", s.getAudienceImportReconciliation))
	mux.Handle("POST /api/v1/audience-imports/{id}/reconciliation", s.require("audience.approve", s.closeAudienceImportReconciliation))
	mux.Handle("POST /api/v1/audience-import-conflicts/{id}/resolve", s.require("audience.approve", s.resolveAudienceImportConflict))
	mux.Handle("POST /api/v1/audience-import-conflicts/batch-resolve", s.require("audience.approve", s.resolveAudienceImportConflictsBatch))
	mux.Handle("GET /api/v1/organisations/{id}/audience-source-trust", s.require("audience.read", s.listAudienceSourceTrust))
	mux.Handle("PUT /api/v1/organisations/{id}/audience-source-trust/{source}", s.require("audience.write", s.upsertAudienceSourceTrust))
	mux.Handle("GET /api/v1/commercial-records", s.require("finance.read", s.listCommercialRecords))
	mux.Handle("GET /api/v1/campaigns/{id}/commercial-record", s.require("finance.read|campaign.approve", s.getCampaignCommercialRecord))
	mux.Handle("POST /api/v1/campaigns/{id}/commercial-record", s.require("finance.write", s.createCommercialRecord))
	mux.Handle("PUT /api/v1/commercial-records/{id}/draft", s.require("finance.write", s.updateCommercialRecordDraft))
	mux.Handle("GET /api/v1/commercial-records/{id}/events", s.require("finance.read", s.listCommercialRecordEvents))
	mux.Handle("POST /api/v1/commercial-records/{id}/submit", s.require("finance.write", s.submitCommercialRecord))
	mux.Handle("POST /api/v1/commercial-records/{id}/decision", s.require("finance.approve", s.decideCommercialRecord))
	mux.Handle("POST /api/v1/commercial-records/{id}/revoke", s.require("finance.approve", s.revokeCommercialRecord))
	mux.Handle("GET /api/v1/campaign-options/sender-pools", s.require("campaign.write", s.listCampaignSenderPools))
	mux.Handle("GET /api/v1/campaign-options/gateway-pools", s.require("campaign.write", s.listCampaignGatewayPools))
	mux.Handle("GET /api/v1/campaigns", s.require("campaign.read", s.listCampaigns))
	mux.Handle("GET /api/v1/campaigns/{id}", s.require("campaign.read", s.getCampaign))
	mux.Handle("GET /api/v1/campaigns/{id}/readiness", s.require("campaign.read", s.getCampaignReadiness))
	mux.Handle("GET /api/v1/campaigns/{id}/capacity-hold-proposal", s.require("campaign.read", s.getCampaignCapacityHoldProposal))
	mux.Handle("POST /api/v1/campaigns/{id}/capacity-hold", s.require("campaign.approve", s.createCampaignCapacityHold))
	mux.Handle("PUT /api/v1/campaigns/{id}/draft", s.require("campaign.write", s.saveCampaignDraft))
	mux.Handle("POST /api/v1/campaigns", s.require("campaign.write", s.createCampaign))
	mux.Handle("POST /api/v1/campaigns/{id}/transition", s.require("campaign.write|campaign.approve|campaign.operate", s.transitionCampaign))
	mux.Handle("POST /api/v1/campaigns/{id}/clone", s.require("campaign.write", s.cloneCampaign))
	mux.Handle("GET /api/v1/campaigns/{id}/workspace", s.require("campaign.read", s.getCampaignWorkspace))
	mux.Handle("PUT /api/v1/campaigns/{id}/tags", s.require("campaign.write", s.setCampaignTags))
	mux.Handle("POST /api/v1/campaigns/{id}/notes", s.require("campaign.write", s.addCampaignNote))
	mux.Handle("POST /api/v1/campaigns/{id}/archive", s.require("campaign.approve", s.archiveCampaign))
	mux.Handle("POST /api/v1/campaigns/{id}/restore", s.require("campaign.approve", s.restoreCampaign))
	mux.Handle("GET /api/v1/campaigns/{id}/cancellation-impact", s.require("campaign.read", s.getCampaignCancellationImpact))
	mux.Handle("POST /api/v1/campaigns/{id}/material-amendment", s.require("campaign.write", s.amendCampaignMaterial))
	mux.Handle("GET /api/v1/campaigns/{id}/material-changes", s.require("campaign.read", s.listCampaignMaterialChanges))
	mux.Handle("GET /api/v1/campaigns/{id}/message-versions", s.require("campaign.read", s.listMessageVersions))
	mux.Handle("POST /api/v1/campaigns/{id}/message-versions", s.require("campaign.write", s.createMessageVersion))
	mux.Handle("POST /api/v1/message-versions/{id}/approve", s.require("campaign.approve", s.approveMessageVersion))
	mux.Handle("POST /api/v1/message-versions/{id}/meta-binding", s.require("campaign.approve", s.createMetaMessageBinding))
	mux.Handle("GET /api/v1/message-versions/{id}/meta-binding", s.require("campaign.read", s.getMetaMessageBinding))
	mux.Handle("POST /api/v1/message-versions/{id}/preview", s.require("campaign.read", s.previewMessageVersion))
	mux.Handle("GET /api/v1/admin/test-recipients", s.require("sender.read", s.listTestRecipients))
	mux.Handle("POST /api/v1/admin/test-recipients", s.require("sender.write", s.createTestRecipient))
	mux.Handle("POST /api/v1/admin/test-recipients/{id}/submit", s.require("sender.write", s.submitTestRecipient))
	mux.Handle("POST /api/v1/admin/test-recipients/{id}/decision", s.require("sender.approve", s.decideTestRecipient))
	mux.Handle("POST /api/v1/admin/test-recipients/{id}/revoke", s.require("sender.approve", s.revokeTestRecipient))
	mux.Handle("GET /api/v1/campaigns/{id}/test-messages", s.require("campaign.read", s.listTestMessages))
	mux.Handle("GET /api/v1/campaigns/{id}/test-message-options", s.require("campaign.write", s.getCampaignTestMessageOptions))
	mux.Handle("POST /api/v1/campaigns/{id}/test-messages", s.require("campaign.write", s.scheduleTestMessage))
	mux.Handle("GET /api/v1/test-messages/{id}", s.require("campaign.read", s.getTestMessage))
	mux.Handle("POST /api/v1/campaigns/{id}/audience-snapshots", s.require("audience.write", s.createAudienceSnapshot))
	mux.Handle("POST /api/v1/campaigns/{id}/audience-snapshots/materialise", s.require("audience.write", s.materialiseAudienceSnapshot))
	mux.Handle("POST /api/v1/campaigns/{id}/audience-materialisations", s.require("audience.write", s.scheduleAudienceMaterialisation))
	mux.Handle("GET /api/v1/campaigns/{id}/audience-materialisations", s.require("audience.read", s.listAudienceMaterialisations))
	mux.Handle("GET /api/v1/audience-materialisations/{id}", s.require("audience.read", s.getAudienceMaterialisation))
	mux.Handle("POST /api/v1/audience-materialisations/{id}/cancel", s.require("audience.approve", s.cancelAudienceMaterialisation))
	mux.Handle("POST /api/v1/campaigns/{id}/release", s.require("campaign.operate", s.releaseCampaignAudience))
	mux.Handle("GET /api/v1/campaigns/{id}/metrics", s.require("campaign.read", s.getCampaignMetrics))
	mux.Handle("GET /api/v1/campaigns/{id}/execution-plan", s.require("campaign.read", s.getCampaignExecutionPlan))
	mux.Handle("GET /api/v1/campaigns/{id}/routing-plans", s.require("campaign.read", s.listCampaignRoutingPlans))
	mux.Handle("POST /api/v1/campaigns/{id}/routing-plans", s.require("campaign.approve", s.createCampaignRoutingPlan))
	mux.Handle("GET /api/v1/routing-plans/{id}", s.require("campaign.read", s.getCampaignRoutingPlan))
	mux.Handle("GET /api/v1/routing-plans/{id}/reservations", s.require("campaign.read", s.listRoutingPlanReservations))
	mux.Handle("GET /api/v1/routing-plans/{id}/pool-report", s.require("campaign.read", s.getRoutingPlanPoolReport))
	mux.Handle("POST /api/v1/routing-plans/{id}/release", s.require("campaign.operate", s.releaseRoutingPlanReservations))
	mux.Handle("POST /api/v1/dispatch-shards/{id}/reallocate", s.require("campaign.operate", s.reallocateDispatchShard))
	mux.Handle("GET /api/v1/dispatch-shards/{id}/reallocations", s.require("campaign.read", s.listDispatchShardReallocations))
	mux.Handle("GET /api/v1/campaigns/{id}/execution-forecast", s.require("campaign.read", s.getCampaignExecutionForecast))
	mux.Handle("GET /api/v1/admin/retention-policies", s.require("retention.read", s.listRetentionPolicies))
	mux.Handle("POST /api/v1/admin/retention-policies", s.require("retention.write", s.createRetentionPolicy))
	mux.Handle("GET /api/v1/admin/retention-policies/{id}", s.require("retention.read", s.getRetentionPolicy))
	mux.Handle("POST /api/v1/admin/retention-policies/{id}/submit", s.require("retention.write", s.submitRetentionPolicy))
	mux.Handle("POST /api/v1/admin/retention-policies/{id}/decision", s.require("retention.approve", s.decideRetentionPolicy))
	mux.Handle("POST /api/v1/admin/retention-policies/{id}/retire", s.require("retention.approve", s.retireRetentionPolicy))
	mux.Handle("GET /api/v1/admin/retention-policies/{id}/events", s.require("retention.read", s.listRetentionPolicyEvents))
	mux.Handle("GET /api/v1/operations/retention-jobs", s.require("retention.read", s.listRetentionJobs))
	mux.Handle("GET /api/v1/operations/alert-policies", s.require("operations.read", s.listAlertPolicies))
	mux.Handle("POST /api/v1/operations/alert-policies", s.require("operations.write", s.createAlertPolicy))
	mux.Handle("POST /api/v1/operations/alert-policies/{id}/submit", s.require("operations.write", s.submitAlertPolicy))
	mux.Handle("POST /api/v1/operations/alert-policies/{id}/decision", s.require("operations.approve", s.decideAlertPolicy))
	mux.Handle("POST /api/v1/operations/alert-policies/{id}/retire", s.require("operations.approve", s.retireAlertPolicy))
	mux.Handle("GET /api/v1/operations/alert-policies/{id}/events", s.require("operations.read", s.listAlertPolicyEvents))
	mux.Handle("GET /api/v1/operations/alerts", s.require("operations.read", s.listOperationalAlerts))
	mux.Handle("POST /api/v1/operations/alerts/{id}/acknowledge", s.require("operations.write", s.acknowledgeOperationalAlert))
	mux.Handle("GET /api/v1/operations/alerts/{id}/events", s.require("operations.read", s.listOperationalAlertEvents))
	mux.Handle("POST /api/v1/operations/alerts/evaluate", s.require("operations.write", s.evaluateOperationalAlerts))
	mux.Handle("GET /api/v1/operations/notifications", s.require("operations.read", s.listOperationalNotifications))
	mux.Handle("GET /api/v1/operations/incidents/{id}/timeline", s.require("operations.read", s.getOperationsIncidentTimeline))
	mux.Handle("GET /api/v1/operations/dashboard", s.require("operations.read", s.operationsDashboard))
	mux.Handle("GET /api/v1/operations/incidents", s.require("operations.read", s.listOperationsIncidents))
	mux.Handle("GET /api/v1/operations/audit-events", s.require("audit.read", s.searchAuditEvents))
	mux.Handle("GET /api/v1/operations/authentication-events", s.require("audit.read", s.searchAuthenticationEvents))
	mux.Handle("GET /api/v1/operations/delivery-exceptions", s.require("operations.read", s.listDeliveryExceptions))
	mux.Handle("POST /api/v1/operations/delivery-exceptions/{id}/resolve", s.require("operations.write", s.resolveDeliveryException))
	mux.Handle("GET /api/v1/operations/jobs", s.require("operations.read", s.listOperationalJobs))
	mux.Handle("GET /api/v1/operations/jobs/summary", s.require("operations.read", s.getOperationalJobSummary))
	mux.Handle("GET /api/v1/operations/jobs/{id}", s.require("operations.read", s.getOperationalJob))
	mux.Handle("GET /api/v1/operations/jobs/{id}/events", s.require("operations.read", s.listOperationalJobEvents))
	mux.Handle("POST /api/v1/operations/jobs/{id}/retry", s.require("operations.write", s.retryOperationalJob))
	mux.Handle("POST /api/v1/operations/jobs/{id}/cancel", s.require("operations.write", s.cancelOperationalJob))
	mux.Handle("POST /api/v1/operations/incidents", s.require("operations.write", s.createOperationsIncident))
	mux.Handle("PUT /api/v1/operations/incidents/{id}", s.require("operations.write", s.updateOperationsIncident))
	mux.Handle("GET /api/v1/campaigns/{id}/report", s.require("report.read", s.getCampaignReport))
	mux.Handle("GET /api/v1/campaigns/{id}/financial-reconciliation", s.require("finance.read", s.getCampaignFinancialReconciliation))
	mux.Handle("GET /api/v1/organisations/{id}/performance-report", s.require("report.read", s.getOrganisationPerformanceReport))
	mux.Handle("GET /api/v1/exports", s.require("export.request|export.approve", s.listExports))
	mux.Handle("POST /api/v1/exports", s.require("export.request", s.requestExport))
	mux.Handle("GET /api/v1/exports/{id}", s.require("export.request|export.approve", s.getExport))
	mux.Handle("POST /api/v1/exports/{id}/decision", s.require("export.approve", s.decideExport))
	mux.Handle("POST /api/v1/exports/{id}/download-authorisations", s.require("export.request", s.authorizeExportDownload))
	mux.Handle("GET /api/v1/exports/{id}/download", s.require("export.request", s.downloadExport))
	mux.Handle("POST /api/v1/exports/{id}/revoke", s.require("export.approve", s.revokeExport))
	mux.Handle("GET /api/v1/admin/reporting-privacy-policies", s.require("reporting_privacy.write", s.listReportingPrivacyPolicies))
	mux.Handle("POST /api/v1/admin/reporting-privacy-policies", s.require("reporting_privacy.write", s.createReportingPrivacyPolicy))
	mux.Handle("GET /api/v1/admin/reporting-privacy-policies/{id}", s.require("reporting_privacy.write", s.getReportingPrivacyPolicy))
	mux.Handle("GET /api/v1/admin/reporting-privacy-policies/{id}/events", s.require("reporting_privacy.write", s.listReportingPrivacyPolicyEvents))
	mux.Handle("POST /api/v1/admin/reporting-privacy-policies/{id}/submit", s.require("reporting_privacy.write", s.submitReportingPrivacyPolicy))
	mux.Handle("POST /api/v1/admin/reporting-privacy-policies/{id}/decision", s.require("reporting_privacy.approve", s.decideReportingPrivacyPolicy))
	mux.Handle("POST /api/v1/admin/reporting-privacy-policies/{id}/retire", s.require("reporting_privacy.approve", s.retireReportingPrivacyPolicy))
	mux.Handle("GET /api/v1/admin/reporting-privacy-policies/resolve", s.require("reporting_privacy.write", s.resolveReportingPrivacyPolicy))
	mux.Handle("GET /api/v1/privacy/cases", s.require("privacy.read", s.listPrivacyCases))
	mux.Handle("POST /api/v1/privacy/cases", s.require("privacy.write", s.createPrivacyCase))
	mux.Handle("GET /api/v1/privacy/cases/{id}", s.require("privacy.read", s.getPrivacyCase))
	mux.Handle("GET /api/v1/privacy/cases/{id}/events", s.require("privacy.read", s.listPrivacyCaseEvents))
	mux.Handle("POST /api/v1/privacy/cases/{id}/assign", s.require("privacy.write", s.assignPrivacyCase))
	mux.Handle("POST /api/v1/privacy/cases/{id}/submit", s.require("privacy.write", s.submitPrivacyCase))
	mux.Handle("POST /api/v1/privacy/cases/{id}/decision", s.require("privacy.approve", s.decidePrivacyCase))
	mux.Handle("POST /api/v1/privacy/cases/{id}/execute", s.require("privacy.execute", s.executePrivacyCase))
	mux.Handle("POST /api/v1/privacy/cases/{id}/exports", s.require("privacy.read", s.requestPrivacyCaseExport))
	mux.Handle("GET /api/v1/privacy/legal-holds", s.require("privacy.hold", s.listPrivacyLegalHolds))
	mux.Handle("POST /api/v1/privacy/legal-holds", s.require("privacy.hold", s.createPrivacyLegalHold))
	mux.Handle("POST /api/v1/privacy/legal-holds/{id}/submit", s.require("privacy.hold", s.submitPrivacyLegalHold))
	mux.Handle("POST /api/v1/privacy/legal-holds/{id}/decision", s.require("privacy.approve", s.decidePrivacyLegalHold))
	mux.Handle("GET /api/v1/privacy/legal-holds/{id}/events", s.require("privacy.hold", s.listPrivacyLegalHoldEvents))
	mux.Handle("POST /api/v1/privacy/legal-holds/{id}/release", s.require("privacy.hold", s.releasePrivacyLegalHold))
	mux.Handle("POST /api/v1/campaigns/{id}/execution/{action}", s.require("campaign.operate", s.executeCampaignAction))
	mux.Handle("GET /api/v1/campaigns/{id}/inbound-metrics", s.require("campaign.read", s.getCampaignInboundMetrics))
	mux.Handle("GET /api/v1/audience-snapshots/{id}", s.require("audience.read", s.getAudienceSnapshot))
	mux.Handle("GET /api/v1/audience-snapshots/overlap", s.require("audience.read", s.getAudienceSnapshotOverlap))
	mux.Handle("GET /api/v1/admin/configurations", s.require("configuration.write", s.listPlatformConfigurations))
	mux.Handle("POST /api/v1/admin/configurations", s.require("configuration.write", s.createPlatformConfiguration))
	mux.Handle("POST /api/v1/admin/configurations/{id}/submit", s.require("configuration.write", s.submitPlatformConfiguration))
	mux.Handle("POST /api/v1/admin/configurations/{id}/decision", s.require("configuration.approve", s.decidePlatformConfiguration))
	mux.Handle("POST /api/v1/admin/configurations/{id}/retire", s.require("configuration.approve", s.retirePlatformConfiguration))
	mux.Handle("POST /api/v1/admin/configurations/{id}/rollback", s.require("configuration.approve", s.rollbackPlatformConfiguration))
	mux.Handle("GET /api/v1/admin/configurations/{id}/events", s.require("configuration.write", s.listPlatformConfigurationEvents))
	mux.Handle("GET /api/v1/admin/maintenance-windows", s.require("operations.read", s.listMaintenanceWindows))
	mux.Handle("GET /api/v1/admin/maintenance-windows/active", s.require("operations.read", s.listActiveMaintenanceWindows))
	mux.Handle("POST /api/v1/admin/maintenance-windows", s.require("operations.write", s.createMaintenanceWindow))
	mux.Handle("POST /api/v1/admin/maintenance-windows/{id}/submit", s.require("operations.write", s.submitMaintenanceWindow))
	mux.Handle("POST /api/v1/admin/maintenance-windows/{id}/decision", s.require("configuration.approve", s.decideMaintenanceWindow))
	mux.Handle("POST /api/v1/admin/maintenance-windows/{id}/end", s.require("operations.write", s.endMaintenanceWindow))
	mux.Handle("GET /api/v1/admin/maintenance-windows/{id}/events", s.require("operations.read", s.listMaintenanceEvents))
	mux.Handle("GET /api/v1/admin/meta-senders", s.require("sender.read", s.listMetaSenders))
	mux.Handle("POST /api/v1/admin/meta-senders", s.require("sender.admin", s.createMetaSender))
	mux.Handle("GET /api/v1/admin/meta-senders/{id}", s.require("sender.read", s.getMetaSender))
	mux.Handle("POST /api/v1/admin/meta-senders/{id}/submit", s.require("sender.admin", s.submitMetaSender))
	mux.Handle("POST /api/v1/admin/meta-senders/{id}/decision", s.require("configuration.approve", s.decideMetaSender))
	mux.Handle("POST /api/v1/admin/meta-senders/{id}/retire", s.require("sender.admin", s.retireMetaSender))
	mux.Handle("POST /api/v1/admin/meta-senders/{id}/verify", s.require("sender.admin", s.verifyMetaSender))
	mux.Handle("POST /api/v1/admin/meta-senders/{id}/templates/sync", s.require("sender.admin", s.syncMetaSenderTemplates))
	mux.Handle("GET /api/v1/admin/meta-senders/{id}/templates", s.require("sender.read", s.listMetaSenderTemplates))
	mux.Handle("GET /api/v1/admin/gateway-pools", s.require("sender.read", s.listGatewayPools))
	mux.Handle("POST /api/v1/admin/gateway-pools", s.require("sender.admin", s.createGatewayPool))
	mux.Handle("GET /api/v1/admin/gateway-pools/{id}", s.require("sender.read", s.getGatewayPool))
	mux.Handle("POST /api/v1/admin/gateway-pools/{id}/submit", s.require("sender.admin", s.submitGatewayPool))
	mux.Handle("POST /api/v1/admin/gateway-pools/{id}/decision", s.require("configuration.approve", s.decideGatewayPool))
	mux.Handle("POST /api/v1/admin/gateway-pools/{id}/retire", s.require("sender.admin", s.retireGatewayPool))
	mux.Handle("GET /api/v1/admin/gateway-pools/{id}/events", s.require("sender.read", s.listGatewayPoolEvents))
	mux.Handle("GET /api/v1/admin/gateway-nodes/{id}", s.require("sender.read", s.getGatewayNode))
	mux.Handle("POST /api/v1/admin/gateway-nodes/{id}/{action}", s.require("sender.admin", s.transitionGatewayNode))
	mux.Handle("GET /api/v1/admin/gateway-nodes/{id}/runtime-events", s.require("sender.read", s.listGatewayRuntimeEvents))
	mux.HandleFunc("POST /api/v1/internal/gateway-nodes/{id}/runtime", s.registerGatewayRuntime)

	mux.Handle("GET /api/v1/admin/provider-capabilities", s.require("configuration.write", s.listProviderCapabilities))
	mux.Handle("POST /api/v1/admin/provider-capabilities", s.require("configuration.write", s.createProviderCapability))
	mux.Handle("POST /api/v1/admin/provider-capabilities/{id}/submit", s.require("configuration.write", s.submitProviderCapability))
	mux.Handle("POST /api/v1/admin/provider-capabilities/{id}/decision", s.require("configuration.approve", s.decideProviderCapability))
	mux.Handle("POST /api/v1/admin/provider-capabilities/{id}/retire", s.require("configuration.approve", s.retireProviderCapability))
	mux.Handle("GET /api/v1/admin/provider-capabilities/{id}/events", s.require("configuration.write", s.listProviderCapabilityEvents))
	mux.Handle("POST /api/v1/admin/provider-capabilities/resolve", s.require("configuration.write", s.resolveProviderCapability))
	mux.Handle("GET /api/v1/admin/sender-pacing-policies", s.require("configuration.write", s.listSenderPacingPolicies))
	mux.Handle("POST /api/v1/admin/sender-pacing-policies", s.require("configuration.write", s.createSenderPacingPolicy))
	mux.Handle("POST /api/v1/admin/sender-pacing-policies/{id}/submit", s.require("configuration.write", s.submitSenderPacingPolicy))
	mux.Handle("POST /api/v1/admin/sender-pacing-policies/{id}/decision", s.require("configuration.approve", s.decideSenderPacingPolicy))
	mux.Handle("POST /api/v1/admin/sender-pacing-policies/resolve", s.require("sender.read", s.resolveSenderPacingPolicy))
	mux.Handle("GET /api/v1/sender-pools", s.require("sender.read", s.listSenderPools))
	mux.Handle("POST /api/v1/sender-pools", s.require("sender.admin", s.createSenderPool))
	mux.Handle("PUT /api/v1/sender-pools/{id}", s.require("sender.admin", s.updateSenderPool))
	mux.Handle("GET /api/v1/sender-pools/{id}/capacity", s.require("sender.read", s.getSenderPoolCapacity))
	mux.Handle("GET /api/v1/sender-nodes", s.require("sender.read", s.listSenderNodes))
	mux.Handle("POST /api/v1/sender-nodes", s.require("sender.admin", s.registerSenderNode))
	mux.Handle("GET /api/v1/sender-sessions", s.require("sender.read", s.listSenderSessions))
	mux.Handle("GET /api/v1/sender-sessions/{id}/health", s.require("sender.read", s.getSenderSessionHealth))
	mux.Handle("POST /api/v1/sender-sessions", s.require("sender.admin", s.registerSenderSession))
	mux.Handle("PUT /api/v1/sender-sessions/{id}/metadata", s.require("sender.admin", s.updateSenderSessionMetadata))
	mux.Handle("GET /api/v1/sender-sessions/{id}/proxy", s.require("sender.read", s.getSenderSessionProxyStatus))
	mux.Handle("PUT /api/v1/sender-sessions/{id}/proxy", s.require("sender.admin", s.configureSenderSessionProxy))
	mux.Handle("DELETE /api/v1/sender-sessions/{id}/proxy", s.require("sender.admin", s.clearSenderSessionProxy))
	mux.Handle("POST /api/v1/sender-sessions/{id}/transition", s.require("sender.operate", s.transitionSenderSession))
	mux.Handle("POST /api/v1/sender-sessions/{id}/quarantine", s.require("sender.operate", s.quarantineSenderSession))
	mux.Handle("POST /api/v1/sender-sessions/{id}/reinstate", s.require("sender.admin", s.reinstateSenderSession))
	mux.Handle("POST /api/v1/sender-sessions/{id}/gateway/create", s.require("sender.admin", s.createGatewaySenderSession))
	mux.Handle("GET /api/v1/sender-sessions/{id}/gateway/health", s.require("sender.read", s.getGatewaySenderSessionHealth))
	mux.Handle("GET /api/v1/sender-sessions/{id}/pairing/qr", s.require("sender.admin", s.getGatewaySenderSessionQR))
	mux.Handle("POST /api/v1/sender-sessions/{id}/pairing/code", s.require("sender.admin", s.getGatewaySenderSessionPairingCode))
	mux.Handle("POST /api/v1/sender-sessions/{id}/start", s.require("sender.operate", s.startGatewaySenderSession))
	mux.Handle("POST /api/v1/sender-sessions/{id}/drain", s.require("sender.operate", s.drainGatewaySenderSession))
	mux.Handle("POST /api/v1/sender-sessions/{id}/resume", s.require("sender.operate", s.resumeGatewaySenderSession))
	mux.Handle("POST /api/v1/sender-sessions/{id}/stop", s.require("sender.operate", s.stopGatewaySenderSession))
	mux.Handle("POST /api/v1/sender-sessions/{id}/logout", s.require("sender.admin", s.logoutGatewaySenderSession))
	mux.Handle("DELETE /api/v1/sender-sessions/{id}", s.require("sender.admin", s.deleteGatewaySenderSession))
	mux.HandleFunc("POST /api/v1/internal/sender-sessions/{id}/heartbeat", s.heartbeatSenderSession)

	var handler http.Handler = mux
	handler = s.recoverPanic(handler)
	handler = s.securityHeaders(handler)
	handler = s.networkAdmission(handler)
	handler = s.maintenanceAdmission(handler)
	handler = s.requestID(handler)
	handler = s.requestLogging(handler)
	return handler
}

func (s *Server) ingestGatewayInboundMessage(w http.ResponseWriter, r *http.Request) {
	if s.deps.OptOutProcessor == nil || len(s.deps.GatewayCallbackSecret) < 32 {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "GATEWAY_INBOUND_UNAVAILABLE", "Gateway inbound processing is not configured.", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.deps.GatewayCallbackMaxBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			httpx.WriteError(w, r, http.StatusRequestEntityTooLarge, "GATEWAY_INBOUND_TOO_LARGE", "The inbound message exceeded the permitted size.", nil)
			return
		}
		httpx.WriteError(w, r, http.StatusBadRequest, "GATEWAY_INBOUND_UNREADABLE", "The inbound message body could not be read.", nil)
		return
	}
	now := time.Now().UTC()
	if err := gateway.VerifyCallbackAny(append([][]byte{s.deps.GatewayCallbackSecret}, s.deps.GatewayCallbackPreviousSecrets...), r.Header.Get(gateway.TimestampHeader), r.Header.Get(gateway.SignatureHeader), body, now, s.deps.GatewayCallbackMaxSkew); err != nil {
		httpx.WriteError(w, r, http.StatusUnauthorized, "GATEWAY_SIGNATURE_INVALID", "The gateway callback could not be authenticated.", nil)
		return
	}
	event, err := gateway.DecodeInboundMessage(body)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "GATEWAY_INBOUND_INVALID", "The inbound message contract is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	if err := event.Validate(now, s.deps.GatewayCallbackMaxSkew); err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "GATEWAY_INBOUND_REJECTED", "The inbound message evidence is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	result, err := s.deps.OptOutProcessor.ProcessInbound(r.Context(), consent.InboundEventReference{
		ClientReference: event.ClientReference, QuotedProviderMessageID: event.QuotedProviderMessageID, SenderMSISDN: event.SenderMSISDN,
		SessionID: event.SessionID, ProviderMessageID: event.ProviderMessageID,
	}, event.EventID, event.MessageText, "gateway:"+event.SessionID+":"+event.EventID)
	if errors.Is(err, delivery.ErrRecipientNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_RECIPIENT_NOT_FOUND", "The inbound message referenced an unknown campaign recipient.", nil)
		return
	}
	if errors.Is(err, consent.ErrLedgerReplayConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "GATEWAY_INBOUND_REPLAY_CONFLICT", "The inbound event identifier was reused with different evidence.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"accepted": true, "recognisedOptOut": result.Recognised, "replayed": result.Replayed,
		"contactId": result.ContactID, "suppressionId": result.Suppression.ID,
	})
}

func (s *Server) ingestGatewayEvent(w http.ResponseWriter, r *http.Request) {
	if s.deps.DeliveryEvents == nil || len(s.deps.GatewayCallbackSecret) < 32 {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "GATEWAY_CALLBACK_UNAVAILABLE", "Gateway callback ingestion is not configured.", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.deps.GatewayCallbackMaxBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			httpx.WriteError(w, r, http.StatusRequestEntityTooLarge, "GATEWAY_EVENT_TOO_LARGE", "The gateway event exceeded the permitted size.", nil)
			return
		}
		httpx.WriteError(w, r, http.StatusBadRequest, "GATEWAY_EVENT_UNREADABLE", "The gateway event body could not be read.", nil)
		return
	}
	now := time.Now().UTC()
	if err := gateway.VerifyCallbackAny(append([][]byte{s.deps.GatewayCallbackSecret}, s.deps.GatewayCallbackPreviousSecrets...), r.Header.Get(gateway.TimestampHeader), r.Header.Get(gateway.SignatureHeader), body, now, s.deps.GatewayCallbackMaxSkew); err != nil {
		// Deliberately do not disclose whether the timestamp or MAC was incorrect.
		httpx.WriteError(w, r, http.StatusUnauthorized, "GATEWAY_SIGNATURE_INVALID", "The gateway callback could not be authenticated.", nil)
		return
	}
	event, err := gateway.DecodeCallback(body)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "GATEWAY_EVENT_INVALID", "The gateway event contract is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	if err := event.Validate(now, s.deps.GatewayCallbackMaxSkew); err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "GATEWAY_EVENT_REJECTED", "The gateway event evidence is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	unmatchedEvidence := delivery.UnmatchedEvent{
		ProviderEventID: event.EventID, ProviderMessageID: event.ProviderMessageID,
		ClientReference: event.ClientReference, EventType: string(event.EventType),
		Payload: append([]byte(nil), body...), OccurredAt: event.OccurredAt.UTC(), ReceivedAt: now,
	}
	queuedUnmatched := false
	if s.deps.UnmatchedDeliveryEvents != nil {
		queuedUnmatched, err = s.deps.UnmatchedDeliveryEvents.Match(r.Context(), unmatchedEvidence)
		if errors.Is(err, delivery.ErrEventDedupMismatch) {
			httpx.WriteError(w, r, http.StatusConflict, "GATEWAY_EVENT_REPLAY_CONFLICT", "The provider event identifier was reused with different evidence.", nil)
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	recipientID := strings.TrimSpace(event.ClientReference)
	if recipientID == "" && strings.TrimSpace(event.ProviderMessageID) != "" {
		resolved, resolveErr := s.deps.DeliveryEvents.GetByProviderMessageID(r.Context(), event.ProviderMessageID)
		if resolveErr != nil {
			err = resolveErr
		} else {
			recipientID = resolved.ID
		}
	}
	var recipient delivery.Recipient
	var changed bool
	if err == nil {
		recipient, changed, err = s.deps.DeliveryEvents.ApplyEvent(r.Context(), recipientID, event.DeliveryEvent())
	}
	if errors.Is(err, delivery.ErrRecipientNotFound) {
		if s.deps.UnmatchedDeliveryEvents != nil {
			queueErr := s.deps.UnmatchedDeliveryEvents.Enqueue(r.Context(), unmatchedEvidence)
			if errors.Is(queueErr, delivery.ErrEventDedupMismatch) {
				httpx.WriteError(w, r, http.StatusConflict, "GATEWAY_EVENT_REPLAY_CONFLICT", "The provider event identifier was reused with different evidence.", nil)
				return
			}
			if queueErr != nil {
				s.internalError(w, r, queueErr)
				return
			}
			httpx.WriteError(w, r, http.StatusServiceUnavailable, "GATEWAY_EVENT_DEFERRED", "The authenticated gateway event was durably queued but could not yet be correlated. Retry the same event identifier and evidence.", map[string]any{"queuedForReconciliation": true})
			return
		}
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_RECIPIENT_NOT_FOUND", "The callback referenced an unknown campaign recipient.", nil)
		return
	}
	if errors.Is(err, delivery.ErrEventDedupMismatch) {
		httpx.WriteError(w, r, http.StatusConflict, "GATEWAY_EVENT_REPLAY_CONFLICT", "The provider event identifier was reused with different evidence.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if queuedUnmatched {
		if resolveErr := s.deps.UnmatchedDeliveryEvents.Resolve(r.Context(), event.EventID, now); resolveErr != nil {
			s.internalError(w, r, resolveErr)
			return
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"accepted": true, "replayed": !changed, "recipientId": recipient.ID,
		"status": recipient.Status, "highestAcknowledgement": recipient.HighestAcknowledgement,
		"reconciliationRequired": recipient.ReconciliationRequired,
	})
}

func (s *Server) downloadSignedMedia(w http.ResponseWriter, r *http.Request) {
	if s.deps.MediaObjects == nil || len(s.deps.MediaDownloadSecret) < 32 {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "MEDIA_DOWNLOAD_UNAVAILABLE", "Media delivery is not configured.", nil)
		return
	}
	query := r.URL.Query()
	key := query.Get("key")
	if err := storage.VerifySignedURL(s.deps.MediaDownloadSecret, key, query.Get("expires"), query.Get("signature"), time.Now().UTC()); err != nil {
		httpx.WriteError(w, r, http.StatusUnauthorized, "MEDIA_DOWNLOAD_INVALID", "The media link is invalid or expired.", nil)
		return
	}
	object, metadata, err := s.deps.MediaObjects.Open(r.Context(), key)
	if errors.Is(err, storage.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "MEDIA_NOT_FOUND", "The requested media object was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	defer object.Close()
	contentType := mime.TypeByExtension(filepath.Ext(key))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(metadata.Size, 10))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `inline; filename="`+strings.ReplaceAll(filepath.Base(key), `"`, "")+`"`)
	http.ServeContent(w, r, filepath.Base(key), metadata.CreatedAt, object)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "startedAt": s.started})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	checks := map[string]string{
		"filterRegistry":       readiness(s.deps.Registry != nil && s.deps.FilterDefinitions != nil),
		"cohortCompiler":       readiness(s.deps.Compiler != nil),
		"organisationService":  readiness(s.deps.Organisations != nil),
		"consentReviewService": readiness(s.deps.ConsentReviews != nil),
		"consentLedgerService": readiness(s.deps.ConsentLedger != nil),
		"identityService":      readiness(s.deps.Identity != nil),
	}
	ready := true
	for name, state := range checks {
		if state != "ok" {
			ready = false
		}
		checks[name] = state
	}
	for _, check := range s.deps.ReadinessChecks {
		if check.Name == "" || check.Check == nil {
			continue
		}
		if err := check.Check(r.Context()); err != nil {
			checks[check.Name] = "failed"
			ready = false
			continue
		}
		checks[check.Name] = "ok"
	}
	status := http.StatusOK
	label := "ready"
	if !ready {
		status = http.StatusServiceUnavailable
		label = "not_ready"
	}
	httpx.WriteJSON(w, status, map[string]any{"status": label, "checks": checks})
}

func (s *Server) listFilterDefinitions(w http.ResponseWriter, r *http.Request) {
	principal, _ := identity.PrincipalFromContext(r.Context())
	if s.deps.FilterDefinitions != nil {
		items, err := s.deps.FilterDefinitions.ListForPermissions(r.Context(), principal.User.HasPermission)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		httpx.WriteListAuto(w, http.StatusOK, items)
		return
	}
	httpx.WriteListAuto(w, http.StatusOK, s.deps.Registry.ListForPermissions(principal.User.HasPermission))
}

func (s *Server) listAllFilterDefinitions(w http.ResponseWriter, r *http.Request) {
	if s.deps.FilterDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "FILTER_ADMIN_UNAVAILABLE", "Filter administration is unavailable.", nil)
		return
	}
	items, err := s.deps.FilterDefinitions.List(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteListAuto(w, http.StatusOK, items)
}
func (s *Server) createFilterDefinition(w http.ResponseWriter, r *http.Request) {
	if s.deps.FilterDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "FILTER_ADMIN_UNAVAILABLE", "Filter administration is unavailable.", nil)
		return
	}
	var input audiencefilter.CreateDefinitionInput
	if err := httpx.DecodeJSON(w, r, 128<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The filter definition is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	item, err := s.deps.FilterDefinitions.Create(r.Context(), input)
	if err != nil {
		writeFilterDefinitionError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, item)
}
func (s *Server) updateFilterDefinition(w http.ResponseWriter, r *http.Request) {
	if s.deps.FilterDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "FILTER_ADMIN_UNAVAILABLE", "Filter administration is unavailable.", nil)
		return
	}
	var input audiencefilter.UpdateDefinitionInput
	if err := httpx.DecodeJSON(w, r, 128<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The filter definition update is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	item, err := s.deps.FilterDefinitions.Update(r.Context(), r.PathValue("code"), input)
	if err != nil {
		writeFilterDefinitionError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}
func writeFilterDefinitionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, audiencefilter.ErrDefinitionNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "FILTER_DEFINITION_NOT_FOUND", "The filter definition was not found.", nil)
	case errors.Is(err, audiencefilter.ErrDefinitionConflict):
		httpx.WriteError(w, r, http.StatusConflict, "FILTER_DEFINITION_CONFLICT", "The filter definition changed; reload before updating.", nil)
	case errors.Is(err, audiencefilter.ErrDefinitionDuplicate):
		httpx.WriteError(w, r, http.StatusConflict, "FILTER_DEFINITION_DUPLICATE", "The filter definition code already exists.", nil)
	case errors.Is(err, audiencefilter.ErrDefinitionInvalid):
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "FILTER_DEFINITION_INVALID", "The filter definition failed governance validation.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "FILTER_DEFINITION_REJECTED", "The filter definition could not be saved.", map[string]any{"detail": err.Error()})
	}
}

func (s *Server) validateCohort(w http.ResponseWriter, r *http.Request) {
	if s.deps.FilterDefinitions != nil {
		if err := s.deps.FilterDefinitions.Refresh(r.Context()); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	var group audiencefilter.Group
	if err := httpx.DecodeJSON(w, r, 1<<20, &group); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The cohort definition is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if err := group.ValidateForPermissions(s.deps.Registry, principal.User.HasPermission); err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_VALIDATION_FAILED", "The cohort definition failed validation.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"valid": true, "definition": group})
}

type compileCohortRequest struct {
	Definition     audiencefilter.Group `json:"definition"`
	OrganisationID string               `json:"organisationId"`
	PurposeID      string               `json:"purposeId"`
	Channel        string               `json:"channel"`
	AsOf           *time.Time           `json:"asOf"`
}

func (s *Server) compileCohort(w http.ResponseWriter, r *http.Request) {
	if s.deps.FilterDefinitions != nil {
		if err := s.deps.FilterDefinitions.Refresh(r.Context()); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	var input compileCohortRequest
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The cohort compile request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	asOf := time.Now().UTC()
	if input.AsOf != nil {
		asOf = input.AsOf.UTC()
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	compiled, err := s.deps.Compiler.CompileForPermissions(input.Definition, cohort.EligibilityContext{
		OrganisationID: input.OrganisationID, PurposeID: input.PurposeID, Channel: input.Channel, AsOf: asOf,
	}, principal.User.HasPermission)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_COMPILE_FAILED", "The cohort could not be compiled.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"valid": true, "compiled": compiled})
}

func (s *Server) estimateCohort(w http.ResponseWriter, r *http.Request) {
	if s.deps.Cohorts == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "COHORT_EXECUTION_UNAVAILABLE", "Cohort execution is unavailable.", nil)
		return
	}
	if s.deps.FilterDefinitions != nil {
		if err := s.deps.FilterDefinitions.Refresh(r.Context()); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	var input compileCohortRequest
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The cohort estimate request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	asOf := time.Now().UTC()
	if input.AsOf != nil {
		asOf = input.AsOf.UTC()
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	estimate, err := s.deps.Cohorts.Estimate(r.Context(), input.Definition, cohort.EligibilityContext{OrganisationID: input.OrganisationID, PurposeID: input.PurposeID, Channel: input.Channel, AsOf: asOf}, principal.User.HasPermission)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_ESTIMATE_FAILED", "The cohort could not be estimated.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, estimate)
}

func (s *Server) listSegments(w http.ResponseWriter, r *http.Request) {
	if s.deps.SegmentDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENTS_UNAVAILABLE", "Saved segments are unavailable.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.SegmentDefinitions.ListPage(r.Context(), r.URL.Query().Get("organisationId"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, segment.ErrInvalidDefinitionCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The segment page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}
func (s *Server) createSegment(w http.ResponseWriter, r *http.Request) {
	if s.deps.SegmentDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENTS_UNAVAILABLE", "Saved segments are unavailable.", nil)
		return
	}
	var input segment.CreateDefinitionInput
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The segment request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	item, err := s.deps.SegmentDefinitions.Create(r.Context(), input, principal.User.HasPermission)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SEGMENT_REJECTED", "The segment could not be created.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, item)
}
func (s *Server) getSegment(w http.ResponseWriter, r *http.Request) {
	if s.deps.SegmentDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENTS_UNAVAILABLE", "Saved segments are unavailable.", nil)
		return
	}
	item, err := s.deps.SegmentDefinitions.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, segment.ErrDefinitionNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "SEGMENT_NOT_FOUND", "The segment was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}
func (s *Server) updateSegment(w http.ResponseWriter, r *http.Request) {
	if s.deps.SegmentDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENTS_UNAVAILABLE", "Saved segments are unavailable.", nil)
		return
	}
	var input segment.UpdateDefinitionInput
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The segment update is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	item, err := s.deps.SegmentDefinitions.Update(r.Context(), r.PathValue("id"), input, principal.User.HasPermission)
	writeSegmentResult(w, r, item, err)
}

type archiveSegmentRequest struct {
	ExpectedVersion int64  `json:"expectedVersion"`
	Reason          string `json:"reason"`
}

func (s *Server) archiveSegment(w http.ResponseWriter, r *http.Request) {
	if s.deps.SegmentDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENTS_UNAVAILABLE", "Saved segments are unavailable.", nil)
		return
	}
	var input archiveSegmentRequest
	if err := httpx.DecodeJSON(w, r, 64<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The archive request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Recent multi-factor verification is required to archive a segment.", nil)
		return
	}
	item, err := s.deps.SegmentDefinitions.Archive(r.Context(), r.PathValue("id"), principal.User.ID, input.Reason, input.ExpectedVersion)
	writeSegmentResult(w, r, item, err)
}
func (s *Server) listSegmentVersions(w http.ResponseWriter, r *http.Request) {
	if s.deps.SegmentDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENTS_UNAVAILABLE", "Saved segments are unavailable.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.SegmentDefinitions.VersionsPage(r.Context(), r.PathValue("id"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, segment.ErrDefinitionNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "SEGMENT_NOT_FOUND", "The segment was not found.", nil)
		return
	}
	if errors.Is(err, segment.ErrInvalidVersionCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The segment-version page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

func (s *Server) cloneSegment(w http.ResponseWriter, r *http.Request) {
	if s.deps.SegmentDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENTS_UNAVAILABLE", "Saved segments are unavailable.", nil)
		return
	}
	var input segment.CloneDefinitionInput
	if err := httpx.DecodeJSON(w, r, 128<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The segment clone request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	item, err := s.deps.SegmentDefinitions.Clone(r.Context(), r.PathValue("id"), input, principal.User.HasPermission)
	if errors.Is(err, segment.ErrDefinitionNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "SEGMENT_NOT_FOUND", "The source segment was not found.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SEGMENT_CLONE_REJECTED", "The segment could not be cloned.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, item)
}

func (s *Server) compareSegmentVersions(w http.ResponseWriter, r *http.Request) {
	if s.deps.SegmentDefinitions == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENTS_UNAVAILABLE", "Saved segments are unavailable.", nil)
		return
	}
	fromVersion, fromErr := strconv.ParseInt(r.URL.Query().Get("fromVersion"), 10, 64)
	toVersion, toErr := strconv.ParseInt(r.URL.Query().Get("toVersion"), 10, 64)
	if fromErr != nil || toErr != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "SEGMENT_VERSIONS_INVALID", "fromVersion and toVersion must be positive integers.", nil)
		return
	}
	result, err := s.deps.SegmentDefinitions.CompareVersions(r.Context(), r.PathValue("id"), fromVersion, toVersion)
	if errors.Is(err, segment.ErrDefinitionNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "SEGMENT_NOT_FOUND", "The segment was not found.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SEGMENT_COMPARISON_REJECTED", "The segment versions could not be compared.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func writeSegmentResult(w http.ResponseWriter, r *http.Request, item segment.Definition, err error) {
	switch {
	case errors.Is(err, segment.ErrDefinitionNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "SEGMENT_NOT_FOUND", "The segment was not found.", nil)
	case errors.Is(err, segment.ErrDefinitionConflict):
		httpx.WriteError(w, r, http.StatusConflict, "SEGMENT_VERSION_CONFLICT", "The segment changed; reload before retrying.", nil)
	case errors.Is(err, segment.ErrDefinitionState):
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SEGMENT_STATE_INVALID", "The segment state does not allow this operation.", nil)
	case err != nil:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SEGMENT_REJECTED", "The segment operation was rejected.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteJSON(w, http.StatusOK, item)
	}
}

func (s *Server) listCountries(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteListAuto(w, http.StatusOK, s.deps.Geography.Countries())
}

func (s *Server) listAreas(w http.ResponseWriter, r *http.Request) {
	level := 0
	if raw := r.URL.Query().Get("level"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 4 {
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_LEVEL", "Geography level must be between 1 and 4.", nil)
			return
		}
		level = parsed
	}
	items := s.deps.Geography.Areas(
		strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("country"))),
		strings.TrimSpace(r.URL.Query().Get("parent")),
		level,
	)
	httpx.WriteListAuto(w, http.StatusOK, items)
}

func (s *Server) listOrganisations(w http.ResponseWriter, r *http.Request) {
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.Organisations.ListPage(r.Context(), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, organisation.ErrInvalidOrganisationCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The organisation page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

func (s *Server) createOrganisation(w http.ResponseWriter, r *http.Request) {
	var input organisation.CreateInput
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The organisation request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	entity, err := s.deps.Organisations.Create(r.Context(), input)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "ORGANISATION_INVALID", "The organisation could not be created.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, entity)
}

func (s *Server) getOrganisation(w http.ResponseWriter, r *http.Request) {
	entity, err := s.deps.Organisations.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, organisation.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "ORGANISATION_NOT_FOUND", "The organisation was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, entity)
}

func (s *Server) updateOrganisation(w http.ResponseWriter, r *http.Request) {
	var input organisation.UpdateInput
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The organisation update is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	entity, err := s.deps.Organisations.Update(r.Context(), r.PathValue("id"), input)
	if errors.Is(err, organisation.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "ORGANISATION_NOT_FOUND", "The organisation was not found.", nil)
		return
	}
	if errors.Is(err, organisation.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "ORGANISATION_VERSION_CONFLICT", "The organisation changed; reload before updating.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "ORGANISATION_UPDATE_INVALID", "The organisation update was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, entity)
}

func (s *Server) setOrganisationStatus(w http.ResponseWriter, r *http.Request) {
	var input organisation.StatusInput
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The organisation status request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	entity, err := s.deps.Organisations.SetStatus(r.Context(), r.PathValue("id"), input)
	if errors.Is(err, organisation.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "ORGANISATION_NOT_FOUND", "The organisation was not found.", nil)
		return
	}
	if errors.Is(err, organisation.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "ORGANISATION_VERSION_CONFLICT", "The organisation changed; reload before changing status.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "ORGANISATION_STATUS_INVALID", "The organisation status change was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, entity)
}

func (s *Server) listOrganisationEvents(w http.ResponseWriter, r *http.Request) {
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.Organisations.ListEventsPage(r.Context(), r.PathValue("id"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, organisation.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "ORGANISATION_NOT_FOUND", "The organisation was not found.", nil)
		return
	}
	if errors.Is(err, organisation.ErrInvalidEventCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The organisation-event page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

func (s *Server) listOrganisationPolicies(w http.ResponseWriter, r *http.Request) {
	if s.deps.OrganisationPolicies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ORGANISATION_POLICY_UNAVAILABLE", "Organisation policy administration is not configured.", nil)
		return
	}
	req, err := httpx.ParsePage(r, 100, 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE", "The organisation-policy page request is invalid.", nil)
		return
	}
	page, err := s.deps.OrganisationPolicies.ListPage(r.Context(), r.PathValue("id"), req.Limit, req.Cursor)
	if errors.Is(err, organisation.ErrInvalidPolicyListCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The organisation-policy page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}
func (s *Server) createOrganisationPolicy(w http.ResponseWriter, r *http.Request) {
	if s.deps.OrganisationPolicies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ORGANISATION_POLICY_UNAVAILABLE", "Organisation policy administration is not configured.", nil)
		return
	}
	var input organisation.Policy
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The organisation policy request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.OrganisationID = r.PathValue("id")
	reason := input.Reason
	value, err := s.deps.OrganisationPolicies.CreateDraft(r.Context(), input, principal.User.ID, reason)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "ORGANISATION_POLICY_INVALID", "The organisation policy could not be created.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, value)
}
func (s *Server) submitOrganisationPolicy(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Reason          string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The organisation policy submission is invalid.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	value, err := s.deps.OrganisationPolicies.Submit(r.Context(), r.PathValue("id"), input.ExpectedVersion, principal.User.ID, input.Reason)
	if errors.Is(err, organisation.ErrPolicyConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "ORGANISATION_POLICY_CONFLICT", "The organisation policy changed; reload before submitting.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "ORGANISATION_POLICY_INVALID", "The organisation policy submission was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}
func (s *Server) decideOrganisationPolicy(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Approve         bool   `json:"approve"`
		Reason          string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The organisation policy decision is invalid.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	value, err := s.deps.OrganisationPolicies.Decide(r.Context(), r.PathValue("id"), input.ExpectedVersion, input.Approve, principal.User.ID, input.Reason)
	if errors.Is(err, organisation.ErrPolicyConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "ORGANISATION_POLICY_CONFLICT", "The organisation policy changed; reload before deciding.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "ORGANISATION_POLICY_INVALID", "The organisation policy decision was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) listCommercialRecords(w http.ResponseWriter, r *http.Request) {
	if s.deps.Commercial == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "COMMERCIAL_UNAVAILABLE", "Commercial governance is not configured.", nil)
		return
	}
	req, err := httpx.ParsePage(r, 100, 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE", "The commercial page request is invalid.", nil)
		return
	}
	page, err := s.deps.Commercial.ListPage(r.Context(), strings.TrimSpace(r.URL.Query().Get("organisationId")), req.Limit, req.Cursor)
	if errors.Is(err, commercial.ErrInvalidListCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The commercial page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}
func (s *Server) createCommercialRecord(w http.ResponseWriter, r *http.Request) {
	if s.deps.Commercial == nil || s.deps.Campaigns == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "COMMERCIAL_UNAVAILABLE", "Commercial governance is not configured.", nil)
		return
	}
	var input commercialDraftRequest
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The commercial record request is invalid.", nil)
		return
	}
	campaignValue, err := s.deps.Campaigns.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if campaignValue.Status != campaign.StatusMessageApproved {
		httpx.WriteError(w, r, http.StatusConflict, "COMMERCIAL_STAGE_INVALID", "Commercial evidence can be created only after campaign message approval.", nil)
		return
	}
	record, recordErr := input.record()
	if recordErr != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COMMERCIAL_INVALID", "The commercial record contains invalid derived values.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	record.CampaignID = campaignValue.ID
	record.OrganisationID = campaignValue.OrganisationID
	value, err := s.deps.Commercial.CreateDraft(r.Context(), record, principal.User.ID, input.Reason)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COMMERCIAL_INVALID", "The commercial record could not be created.", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, value)
}
func (s *Server) submitCommercialRecord(w http.ResponseWriter, r *http.Request) {
	if s.deps.Commercial == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "COMMERCIAL_UNAVAILABLE", "Commercial governance is not configured.", nil)
		return
	}
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Reason          string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The commercial submission is invalid.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	value, err := s.deps.Commercial.Submit(r.Context(), r.PathValue("id"), input.ExpectedVersion, principal.User.ID, input.Reason)
	if errors.Is(err, commercial.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "COMMERCIAL_CONFLICT", "The commercial record changed; reload before submitting.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COMMERCIAL_INVALID", "The commercial submission was rejected.", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}
func (s *Server) decideCommercialRecord(w http.ResponseWriter, r *http.Request) {
	if s.deps.Commercial == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "COMMERCIAL_UNAVAILABLE", "Commercial governance is not configured.", nil)
		return
	}
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Approve         bool   `json:"approve"`
		Reason          string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The commercial decision is invalid.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	value, err := s.deps.Commercial.Decide(r.Context(), r.PathValue("id"), input.ExpectedVersion, input.Approve, principal.User.ID, input.Reason)
	if errors.Is(err, commercial.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "COMMERCIAL_CONFLICT", "The commercial record changed; reload before deciding.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COMMERCIAL_INVALID", "The commercial decision was rejected.", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}
func (s *Server) revokeCommercialRecord(w http.ResponseWriter, r *http.Request) {
	if s.deps.Commercial == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "COMMERCIAL_UNAVAILABLE", "Commercial governance is not configured.", nil)
		return
	}
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Reason          string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The commercial revocation is invalid.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	value, err := s.deps.Commercial.Revoke(r.Context(), r.PathValue("id"), input.ExpectedVersion, principal.User.ID, input.Reason)
	if errors.Is(err, commercial.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "COMMERCIAL_CONFLICT", "The commercial record changed; reload before revoking.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COMMERCIAL_INVALID", "The commercial revocation was rejected.", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) listConsentReviews(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.ParsePage(r, 100, 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE", "The consent-review page request is invalid.", nil)
		return
	}
	page, err := s.deps.ConsentReviews.ListPage(r.Context(), strings.TrimSpace(r.URL.Query().Get("organisationId")), req.Limit, req.Cursor)
	if errors.Is(err, consent.ErrInvalidReviewListCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The consent-review page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

func (s *Server) createConsentReview(w http.ResponseWriter, r *http.Request) {
	var input consent.CreateInput
	if err := httpx.DecodeJSON(w, r, 2<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The consent-review request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.CreatedBy = principal.User.ID
	if issue := validateConsentReviewReferences(input, true); issue != nil {
		s.writeConsentCreationError(w, r, issue)
		return
	}
	entity, err := s.deps.ConsentReviews.Create(r.Context(), input)
	if err != nil {
		s.writeConsentCreationError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, entity)
}

func (s *Server) decideConsentReview(w http.ResponseWriter, r *http.Request) {
	var input consent.DecisionInput
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The consent decision is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ReviewerID = principal.User.ID
	entity, err := s.deps.ConsentReviews.Decide(r.Context(), r.PathValue("id"), input)
	if errors.Is(err, consent.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CONSENT_REVIEW_NOT_FOUND", "The consent review was not found.", nil)
		return
	}
	if errors.Is(err, consent.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "CONSENT_VERSION_CONFLICT", "The consent review changed; reload before deciding.", nil)
		return
	}
	var inputError *consent.InputError
	switch {
	case errors.Is(err, consent.ErrIndependentReviewer):
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CONSENT_INDEPENDENT_REVIEWER_REQUIRED", "A different authorised reviewer must decide this review.", nil)
	case errors.Is(err, organisation.ErrNotActive):
		httpx.WriteError(w, r, http.StatusConflict, "ORGANISATION_NOT_ACTIVE", "The organisation must be active before approving consent.", nil)
	case errors.As(err, &inputError):
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CONSENT_DECISION_INVALID", inputError.Reason, map[string]any{"fields": map[string]string{inputError.Field: inputError.Reason}})
	case err != nil:
		s.internalError(w, r, err)
	default:
		httpx.WriteJSON(w, http.StatusOK, entity)
	}
}

func (s *Server) listCampaigns(w http.ResponseWriter, r *http.Request) {
	pageRequest, err := httpx.ParsePage(r, 100, 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_REQUEST", "The campaign page request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	organisationID := strings.TrimSpace(r.URL.Query().Get("organisationId"))
	if organisationID != "" && !audienceImportOrganisationIDPattern.MatchString(organisationID) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_ORGANISATION_ID", "organisationId must be a canonical UUID.", nil)
		return
	}
	status := campaign.Status(strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status"))))
	var page campaign.Page
	if organisationID != "" || status != "" {
		page, err = s.deps.Campaigns.ListFiltered(r.Context(), campaign.ListFilter{OrganisationID: organisationID, Status: status}, pageRequest.Limit, pageRequest.Cursor)
	} else {
		page, err = s.deps.Campaigns.List(r.Context(), pageRequest.Limit, pageRequest.Cursor)
	}
	if err != nil {
		switch {
		case strings.Contains(err.Error(), "page cursor"):
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The campaign page cursor is invalid.", nil)
		case strings.Contains(err.Error(), "status filter"):
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_CAMPAIGN_STATUS", "The campaign status filter is invalid.", nil)
		default:
			s.internalError(w, r, err)
		}
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

func (s *Server) createCampaign(w http.ResponseWriter, r *http.Request) {
	var input campaign.CreateInput
	if err := httpx.DecodeJSON(w, r, 2<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The campaign request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.CreatedBy = principal.User.ID
	review, err := s.deps.ConsentReviews.Get(r.Context(), input.ConsentReviewID)
	if errors.Is(err, consent.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CONSENT_REVIEW_NOT_FOUND", "The selected consent review does not exist.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if review.OrganisationID != input.OrganisationID {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CONSENT_ORGANISATION_MISMATCH", "The consent review does not belong to the selected organisation.", nil)
		return
	}
	entity, err := s.deps.Campaigns.Create(r.Context(), input)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_INVALID", "The campaign could not be created.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, entity)
}

func (s *Server) cloneCampaign(w http.ResponseWriter, r *http.Request) {
	if s.deps.Campaigns == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "CAMPAIGNS_UNAVAILABLE", "Campaign management is unavailable.", nil)
		return
	}
	var input campaign.CloneInput
	if err := httpx.DecodeJSON(w, r, 256<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The campaign clone request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	value, err := s.deps.Campaigns.Clone(r.Context(), r.PathValue("id"), input)
	switch {
	case errors.Is(err, campaign.ErrNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The source campaign was not found.", nil)
	case errors.Is(err, organisation.ErrNotActive):
		httpx.WriteError(w, r, http.StatusConflict, "ORGANISATION_NOT_ACTIVE", "The organisation must be active before a campaign can be cloned.", nil)
	case err != nil:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_CLONE_REJECTED", "The campaign could not be cloned.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteJSON(w, http.StatusCreated, value)
	}
}

func (s *Server) getCampaignWorkspace(w http.ResponseWriter, r *http.Request) {
	if s.deps.CampaignWorkspace == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "CAMPAIGN_WORKSPACE_UNAVAILABLE", "Campaign workspace is unavailable.", nil)
		return
	}
	value, err := s.deps.CampaignWorkspace.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) setCampaignTags(w http.ResponseWriter, r *http.Request) {
	if s.deps.CampaignWorkspace == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "CAMPAIGN_WORKSPACE_UNAVAILABLE", "Campaign workspace is unavailable.", nil)
		return
	}
	var input campaignworkspace.SetTagsInput
	if err := httpx.DecodeJSON(w, r, 128<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The tag request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	value, err := s.deps.CampaignWorkspace.SetTags(r.Context(), r.PathValue("id"), input)
	switch {
	case errors.Is(err, campaignworkspace.ErrConflict):
		httpx.WriteError(w, r, http.StatusConflict, "VERSION_CONFLICT", "The campaign workspace changed; reload and retry.", nil)
	case err != nil:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_TAGS_REJECTED", "The campaign tags could not be updated.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteJSON(w, http.StatusOK, value)
	}
}

func (s *Server) addCampaignNote(w http.ResponseWriter, r *http.Request) {
	if s.deps.CampaignWorkspace == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "CAMPAIGN_WORKSPACE_UNAVAILABLE", "Campaign workspace is unavailable.", nil)
		return
	}
	var input campaignworkspace.AddNoteInput
	if err := httpx.DecodeJSON(w, r, 128<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The note request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	value, err := s.deps.CampaignWorkspace.AddNote(r.Context(), r.PathValue("id"), input)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_NOTE_REJECTED", "The campaign note could not be added.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, value)
}

func (s *Server) archiveCampaign(w http.ResponseWriter, r *http.Request) {
	s.setCampaignArchive(w, r, true)
}
func (s *Server) restoreCampaign(w http.ResponseWriter, r *http.Request) {
	s.setCampaignArchive(w, r, false)
}
func (s *Server) setCampaignArchive(w http.ResponseWriter, r *http.Request, archived bool) {
	if s.deps.CampaignWorkspace == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "CAMPAIGN_WORKSPACE_UNAVAILABLE", "Campaign workspace is unavailable.", nil)
		return
	}
	var input campaignworkspace.ArchiveInput
	if err := httpx.DecodeJSON(w, r, 64<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The archive request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Recent multi-factor verification is required.", nil)
		return
	}
	var value campaignworkspace.Workspace
	var err error
	if archived {
		value, err = s.deps.CampaignWorkspace.Archive(r.Context(), r.PathValue("id"), input)
	} else {
		value, err = s.deps.CampaignWorkspace.Restore(r.Context(), r.PathValue("id"), input)
	}
	switch {
	case errors.Is(err, campaignworkspace.ErrConflict):
		httpx.WriteError(w, r, http.StatusConflict, "VERSION_CONFLICT", "The campaign workspace changed; reload and retry.", nil)
	case err != nil:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_ARCHIVE_REJECTED", "The archive state could not be changed.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteJSON(w, http.StatusOK, value)
	}
}

func (s *Server) getCampaignCancellationImpact(w http.ResponseWriter, r *http.Request) {
	if s.deps.CampaignWorkspace == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "CAMPAIGN_WORKSPACE_UNAVAILABLE", "Campaign workspace is unavailable.", nil)
		return
	}
	value, err := s.deps.CampaignWorkspace.CancellationImpact(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) transitionCampaign(w http.ResponseWriter, r *http.Request) {
	var input campaign.TransitionInput
	if err := httpx.DecodeJSON(w, r, 2<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The campaign transition request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.ActorID = principal.User.ID
	switch input.Action {
	case campaign.ActionStartDispatch, campaign.ActionPause, campaign.ActionResume,
		campaign.ActionCancel, campaign.ActionComplete:
		httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_EXECUTION_ROUTE_REQUIRED", "Execution lifecycle actions must use the governed campaign execution endpoint.", nil)
		return
	}
	if input.Action == campaign.ActionApproveFinal && !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		s.deps.Identity.RecordStepUpRequired(r.Context(), principal.User.ID, "campaign.final_approval", authenticationAttempt(r, principal.User.Email))
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Recent multi-factor verification is required for final campaign approval.", nil)
		return
	}
	if !authorisedForCampaignAction(principal.User, input.Action) {
		httpx.WriteError(w, r, http.StatusForbidden, "PERMISSION_DENIED", "The user is not authorised for this campaign action.", nil)
		return
	}
	current, err := s.deps.Campaigns.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if input.Action == campaign.ActionApproveCommercial {
		if s.deps.Execution == nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, "PILOT_ADMISSION_UNAVAILABLE", "Campaign pilot admission is unavailable.", nil)
			return
		}
		entity, pilotErr := s.deps.Execution.ApproveCommercial(r.Context(), r.PathValue("id"), input)
		if errors.Is(pilotErr, campaign.ErrNotFound) {
			httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
			return
		}
		if errors.Is(pilotErr, campaign.ErrConflict) {
			httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_VERSION_CONFLICT", "The campaign changed; reload before retrying.", nil)
			return
		}
		if pilotErr != nil {
			httpx.WriteError(w, r, http.StatusUnprocessableEntity, "PILOT_EVIDENCE_INCOMPLETE", "An accepted exact-route controlled test and authoritative capacity hold are required before commercial campaign approval.", nil)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, entity)
		return
	}
	if err := s.resolveCampaignEvidence(r.Context(), current, &input); err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_EVIDENCE_INVALID", "Authoritative campaign evidence did not satisfy the requested transition.", map[string]any{"detail": err.Error()})
		return
	}
	var entity campaign.Campaign
	if input.Action == campaign.ActionApproveFinal {
		if s.deps.Execution == nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, "PILOT_ADMISSION_UNAVAILABLE", "Campaign pilot admission is unavailable.", nil)
			return
		}
		entity, err = s.deps.Execution.ApproveFinal(r.Context(), r.PathValue("id"), input)
	} else {
		entity, err = s.deps.Campaigns.Transition(r.Context(), r.PathValue("id"), input)
	}
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if errors.Is(err, campaign.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_VERSION_CONFLICT", "The campaign changed; reload before retrying.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_TRANSITION_REJECTED", "The campaign transition was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, entity)
}

func (s *Server) amendCampaignMaterial(w http.ResponseWriter, r *http.Request) {
	var input campaign.MaterialAmendmentInput
	if err := httpx.DecodeJSON(w, r, 2<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The material amendment request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		s.deps.Identity.RecordStepUpRequired(r.Context(), principal.User.ID, "campaign.material_amendment", authenticationAttempt(r, principal.User.Email))
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Recent multi-factor verification is required for a material campaign amendment.", nil)
		return
	}
	input.ActorID = principal.User.ID
	current, err := s.deps.Campaigns.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if input.ChangeAudience {
		snapshot, err := s.deps.Snapshots.Get(r.Context(), input.AudienceSnapshotID)
		if err != nil || snapshot.CampaignID != current.ID {
			httpx.WriteError(w, r, http.StatusUnprocessableEntity, "AUDIENCE_SNAPSHOT_INVALID", "The replacement audience snapshot is not authoritative for this campaign.", nil)
			return
		}
		input.AudienceSnapshotHash = snapshot.SnapshotHash
		input.EligibleAudienceCount = snapshot.EligibleCount
	}
	if input.ChangeMessage {
		version, err := s.deps.Messages.Get(r.Context(), input.MessageVersionID)
		if err != nil || version.CampaignID != current.ID || version.Status != message.StatusApproved {
			httpx.WriteError(w, r, http.StatusUnprocessableEntity, "MESSAGE_VERSION_INVALID", "The replacement message version is not an approved version for this campaign.", nil)
			return
		}
		input.MessageContentHash = version.ContentHash
	}
	entity, err := s.deps.Campaigns.AmendMaterial(r.Context(), current.ID, input)
	if errors.Is(err, campaign.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_VERSION_CONFLICT", "The campaign changed; reload before retrying.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_AMENDMENT_REJECTED", "The material amendment was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, entity)
}

func (s *Server) listCampaignMaterialChanges(w http.ResponseWriter, r *http.Request) {
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.Campaigns.ListMaterialChangesPage(r.Context(), r.PathValue("id"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if errors.Is(err, campaign.ErrInvalidMaterialChangeCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The campaign material-change page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

type audienceImportMetadata struct {
	OrganisationID      string                 `json:"organisationId"`
	ConsentReviewID     string                 `json:"consentReviewId"`
	PurposeID           string                 `json:"purposeId"`
	Channel             string                 `json:"channel"`
	WordingVersion      string                 `json:"wordingVersion"`
	SourceName          string                 `json:"sourceName"`
	SourceSystem        string                 `json:"sourceSystem,omitempty"`
	DefaultCountryISO2  string                 `json:"defaultCountryIso2,omitempty"`
	TemplateVersion     string                 `json:"templateVersion"`
	MappingDefinitionID string                 `json:"mappingDefinitionId,omitempty"`
	Mapping             importer.ColumnMapping `json:"mapping"`
	UpdatePolicy        importer.UpdatePolicy  `json:"updatePolicy"`
}

func (s *Server) intakeAudienceImport(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceImportIntake == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_IMPORT_INTAKE_UNAVAILABLE", "Secure audience-import intake is not configured.", nil)
		return
	}
	requestKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if err := importer.ValidateIdempotencyKey(requestKey); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "A valid Idempotency-Key header is required.", map[string]any{"detail": err.Error()})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.deps.MaxImportFileBytes+(256<<10))
	reader, err := r.MultipartReader()
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "MULTIPART_REQUIRED", "The import must use multipart/form-data.", nil)
		return
	}
	metadataPart, err := reader.NextPart()
	if err != nil || metadataPart.FormName() != "metadata" || metadataPart.FileName() != "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "IMPORT_METADATA_FIRST", "The first multipart part must be a metadata JSON field.", nil)
		return
	}
	metadataBytes, err := io.ReadAll(io.LimitReader(metadataPart, (64<<10)+1))
	_ = metadataPart.Close()
	if err != nil || len(metadataBytes) > 64<<10 {
		httpx.WriteError(w, r, http.StatusBadRequest, "IMPORT_METADATA_INVALID", "Import metadata is unreadable or too large.", nil)
		return
	}
	var metadata audienceImportMetadata
	decoder := json.NewDecoder(strings.NewReader(string(metadataBytes)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&metadata); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "IMPORT_METADATA_INVALID", "Import metadata is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "IMPORT_METADATA_INVALID", "Import metadata contains trailing JSON.", nil)
		return
	}
	if strings.TrimSpace(metadata.MappingDefinitionID) != "" {
		if s.deps.AudienceImportMappings == nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, "IMPORT_MAPPING_UNAVAILABLE", "Audience import mapping administration is unavailable.", nil)
			return
		}
		definition, mappingErr := s.deps.AudienceImportMappings.Get(r.Context(), metadata.MappingDefinitionID)
		if mappingErr != nil || definition.Status != importer.MappingActive || (definition.OrganisationID != "" && definition.OrganisationID != metadata.OrganisationID) || (definition.SourceSystem != "" && !strings.EqualFold(definition.SourceSystem, metadata.SourceSystem)) {
			httpx.WriteError(w, r, http.StatusUnprocessableEntity, "IMPORT_MAPPING_INVALID", "The selected import mapping is not active or does not match the organisation and source.", nil)
			return
		}
		metadata.Mapping = definition.Mapping
		metadata.Mapping.Worksheet = definition.Worksheet
		metadata.TemplateVersion = definition.TemplateVersion
	}
	filePart, err := reader.NextPart()
	if err != nil || filePart.FormName() != "file" || strings.TrimSpace(filePart.FileName()) == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "IMPORT_FILE_REQUIRED", "The metadata part must be followed by exactly one file part.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	batch, created, intakeErr := s.deps.AudienceImportIntake.Intake(r.Context(), importer.IntakeInput{
		OrganisationID: metadata.OrganisationID, ConsentReviewID: metadata.ConsentReviewID, PurposeID: metadata.PurposeID,
		Channel: metadata.Channel, WordingVersion: metadata.WordingVersion, SourceName: metadata.SourceName,
		SourceSystem: metadata.SourceSystem, DefaultCountryISO2: metadata.DefaultCountryISO2,
		OriginalFilename: filePart.FileName(), TemplateVersion: metadata.TemplateVersion, MappingDefinitionID: metadata.MappingDefinitionID, Mapping: metadata.Mapping,
		UpdatePolicy: metadata.UpdatePolicy, UploadedBy: principal.User.ID, ClientRequestID: requestKey,
	}, filePart)
	_ = filePart.Close()
	if extra, extraErr := reader.NextPart(); extraErr == nil {
		_ = extra.Close()
		httpx.WriteError(w, r, http.StatusBadRequest, "IMPORT_MULTIPART_EXTRA", "Only metadata and one file part are permitted.", nil)
		return
	}
	if intakeErr != nil {
		status := http.StatusUnprocessableEntity
		code := "AUDIENCE_IMPORT_REJECTED"
		switch {
		case errors.Is(intakeErr, importer.ErrImportReplayConflict), errors.Is(intakeErr, importer.ErrDuplicateImportFile):
			status, code = http.StatusConflict, "AUDIENCE_IMPORT_REPLAY_CONFLICT"
		case errors.Is(intakeErr, storage.ErrKeyConflict):
			status, code = http.StatusConflict, "AUDIENCE_IMPORT_OBJECT_CONFLICT"
		case errors.Is(intakeErr, storage.ErrTooLarge):
			status, code = http.StatusRequestEntityTooLarge, "AUDIENCE_IMPORT_TOO_LARGE"
		default:
			if batch.ID != "" && batch.MalwareStatus == importer.MalwareFailed {
				status, code = http.StatusBadGateway, "MALWARE_SCANNER_UNAVAILABLE"
			}
		}
		details := map[string]any{"detail": intakeErr.Error()}
		if batch.ID != "" {
			details["importId"], details["status"] = batch.ID, batch.Status
		}
		httpx.WriteError(w, r, status, code, "The audience import could not be accepted.", details)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, map[string]any{"created": created, "import": batch})
}

func (s *Server) getAudienceImportReconciliation(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceReconciliation == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "IMPORT_RECONCILIATION_UNAVAILABLE", "Audience import reconciliation is unavailable.", nil)
		return
	}
	if r.URL.Query().Get("closed") == "true" {
		record, err := s.deps.AudienceReconciliation.Get(r.Context(), r.PathValue("id"))
		if errors.Is(err, importer.ErrImportNotFound) {
			httpx.WriteError(w, r, http.StatusNotFound, "IMPORT_RECONCILIATION_NOT_FOUND", "No closed reconciliation exists for this import.", nil)
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, record)
		return
	}
	result, err := s.deps.AudienceReconciliation.Preview(r.Context(), r.PathValue("id"))
	if errors.Is(err, importer.ErrImportNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "AUDIENCE_IMPORT_NOT_FOUND", "The audience import was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

type closeImportReconciliationRequest struct {
	Reason string `json:"reason"`
}

func (s *Server) closeAudienceImportReconciliation(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceReconciliation == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "IMPORT_RECONCILIATION_UNAVAILABLE", "Audience import reconciliation is unavailable.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Recent multi-factor verification is required to close import reconciliation.", nil)
		return
	}
	var input closeImportReconciliationRequest
	if err := httpx.DecodeJSON(w, r, 64<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The reconciliation closure request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	record, created, err := s.deps.AudienceReconciliation.Close(r.Context(), r.PathValue("id"), principal.User.ID, input.Reason)
	switch {
	case errors.Is(err, importer.ErrImportNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "AUDIENCE_IMPORT_NOT_FOUND", "The audience import was not found.", nil)
	case errors.Is(err, importer.ErrReconciliationNotReady):
		httpx.WriteError(w, r, http.StatusConflict, "IMPORT_RECONCILIATION_NOT_READY", "The import cannot be closed until totals balance and pending conflicts are resolved.", nil)
	case errors.Is(err, importer.ErrReconciliationConflict):
		httpx.WriteError(w, r, http.StatusConflict, "IMPORT_RECONCILIATION_CONFLICT", "A different reconciliation record already exists.", nil)
	case err != nil:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "IMPORT_RECONCILIATION_REJECTED", "The import reconciliation could not be closed.", map[string]any{"detail": err.Error()})
	default:
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		httpx.WriteJSON(w, status, record)
	}
}

func (s *Server) listAudienceImportConflicts(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceConflicts == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_CONFLICTS_UNAVAILABLE", "Audience conflict review is not configured.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.AudienceConflicts.ListPage(r.Context(), r.PathValue("id"), importer.ConflictStatus(strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if err != nil {
		if errors.Is(err, importer.ErrInvalidConflictCursor) {
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The audience-conflict page cursor is invalid.", nil)
			return
		}
		httpx.WriteError(w, r, http.StatusBadRequest, "AUDIENCE_CONFLICT_QUERY_INVALID", "The conflict query is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

type resolveAudienceConflictsBatchRequest struct {
	Decisions []importer.ConflictDecision `json:"decisions"`
}

func (s *Server) resolveAudienceImportConflictsBatch(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceConflicts == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_CONFLICTS_UNAVAILABLE", "Audience conflict review is not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Recent multi-factor verification is required to resolve profile conflicts.", nil)
		return
	}
	var input resolveAudienceConflictsBatchRequest
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The batch conflict resolution request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	result, err := s.deps.AudienceConflicts.ResolveBatch(r.Context(), input.Decisions, principal.User.ID)
	switch {
	case errors.Is(err, importer.ErrConflictNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "AUDIENCE_CONFLICT_NOT_FOUND", "A conflict in the batch was not found.", nil)
	case errors.Is(err, importer.ErrConflictVersion):
		httpx.WriteError(w, r, http.StatusConflict, "AUDIENCE_CONFLICT_VERSION", "A conflict changed; reload before retrying the batch.", nil)
	case errors.Is(err, importer.ErrConflictState):
		httpx.WriteError(w, r, http.StatusConflict, "AUDIENCE_CONFLICT_STATE", "A conflict in the batch is no longer pending.", nil)
	case err != nil:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "AUDIENCE_CONFLICT_BATCH_REJECTED", "The batch conflict resolution was rejected.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteJSON(w, http.StatusOK, result)
	}
}

type resolveAudienceConflictRequest struct {
	Resolution      importer.ConflictResolution `json:"resolution"`
	Reason          string                      `json:"reason"`
	ExpectedVersion int64                       `json:"expectedVersion"`
}

func (s *Server) resolveAudienceImportConflict(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceConflicts == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_CONFLICTS_UNAVAILABLE", "Audience conflict review is not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	var input resolveAudienceConflictRequest
	if !decodeStrictJSON(w, r, &input) {
		return
	}
	value, err := s.deps.AudienceConflicts.Resolve(r.Context(), r.PathValue("id"), input.Resolution, input.Reason, principal.User.ID, input.ExpectedVersion)
	switch {
	case errors.Is(err, importer.ErrConflictNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "AUDIENCE_CONFLICT_NOT_FOUND", "The audience conflict was not found.", nil)
	case errors.Is(err, importer.ErrConflictVersion):
		httpx.WriteError(w, r, http.StatusConflict, "AUDIENCE_CONFLICT_VERSION", "The conflict changed; reload before retrying.", nil)
	case errors.Is(err, importer.ErrConflictState):
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "AUDIENCE_CONFLICT_STATE", "The conflict is no longer pending.", nil)
	case err != nil:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "AUDIENCE_CONFLICT_RESOLUTION_REJECTED", "The conflict resolution was rejected.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteJSON(w, http.StatusOK, value)
	}
}

func (s *Server) listAudienceSourceTrust(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceSourceTrust == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_SOURCE_TRUST_UNAVAILABLE", "Audience source-trust governance is not configured.", nil)
		return
	}
	items, err := s.deps.AudienceSourceTrust.List(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "AUDIENCE_SOURCE_TRUST_QUERY_INVALID", "The source-trust query is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteListAuto(w, http.StatusOK, items)
}

type upsertAudienceSourceTrustRequest struct {
	TrustLevel      int    `json:"trustLevel"`
	Reason          string `json:"reason"`
	ExpectedVersion int64  `json:"expectedVersion"`
}

func (s *Server) upsertAudienceSourceTrust(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceSourceTrust == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_SOURCE_TRUST_UNAVAILABLE", "Audience source-trust governance is not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	var input upsertAudienceSourceTrustRequest
	if !decodeStrictJSON(w, r, &input) {
		return
	}
	value, err := s.deps.AudienceSourceTrust.Upsert(r.Context(), r.PathValue("id"), r.PathValue("source"), input.TrustLevel, input.Reason, principal.User.ID, input.ExpectedVersion)
	if errors.Is(err, importer.ErrSourceTrustVersion) {
		httpx.WriteError(w, r, http.StatusConflict, "AUDIENCE_SOURCE_TRUST_VERSION", "The source-trust policy changed; reload before retrying.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "AUDIENCE_SOURCE_TRUST_REJECTED", "The source-trust policy was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) getAudienceImport(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceImports == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_IMPORTS_UNAVAILABLE", "Audience-import records are not configured.", nil)
		return
	}
	batch, err := s.deps.AudienceImports.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, importer.ErrImportNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "AUDIENCE_IMPORT_NOT_FOUND", "The audience import was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, batch)
}

type approveAudienceImportRequest struct {
	ExpectedVersion int64 `json:"expectedVersion"`
}

func (s *Server) continueAudienceImport(w http.ResponseWriter, r *http.Request) {
	s.startAudienceMerge(w, r, true)
}

func (s *Server) approveAudienceImport(w http.ResponseWriter, r *http.Request) {
	s.startAudienceMerge(w, r, false)
}

func (s *Server) startAudienceMerge(w http.ResponseWriter, r *http.Request, ownUpload bool) {
	if s.deps.AudienceImports == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_IMPORTS_UNAVAILABLE", "Audience-import records are not configured.", nil)
		return
	}
	auditAction := "audience_import.approve"
	if ownUpload {
		auditAction = "audience_import.continue"
	}
	var input approveAudienceImportRequest
	if err := httpx.DecodeJSON(w, r, 64<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The import request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		s.deps.Identity.RecordStepUpRequired(r.Context(), principal.User.ID, auditAction, authenticationAttempt(r, principal.User.Email))
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Verify your identity again to update contacts.", nil)
		return
	}
	action := s.deps.AudienceImports.Approve
	if ownUpload {
		action = s.deps.AudienceImports.ContinueUpload
	}
	batch, err := action(r.Context(), r.PathValue("id"), principal.User.ID, input.ExpectedVersion)
	switch {
	case errors.Is(err, importer.ErrImportNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "AUDIENCE_IMPORT_NOT_FOUND", "The audience import was not found.", nil)
	case errors.Is(err, importer.ErrImportConflict):
		httpx.WriteError(w, r, http.StatusConflict, "AUDIENCE_IMPORT_VERSION_CONFLICT", "The audience import changed. Reload the results before continuing.", nil)
	case err != nil:
		if ownUpload {
			switch {
			case errors.Is(err, importer.ErrMakerChecker):
				httpx.WriteError(w, r, http.StatusForbidden, "UPLOAD_OWNER_REQUIRED", "Only the operator who uploaded this file can continue it.", nil)
			case errors.Is(err, importer.ErrImportApprovalEvidence), errors.Is(err, importer.ErrImportScanRequired), errors.Is(err, importer.ErrImportTransition):
				httpx.WriteError(w, r, http.StatusUnprocessableEntity, "UPLOAD_NOT_READY", "Check the upload, scan results and current consent record before continuing.", nil)
			default:
				s.internalError(w, r, err)
			}
			return
		}
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "AUDIENCE_IMPORT_APPROVAL_REJECTED", "The audience import approval was rejected.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteJSON(w, http.StatusOK, batch)
	}
}

type cancelAudienceImportRequest struct {
	ExpectedVersion int64  `json:"expectedVersion"`
	Reason          string `json:"reason"`
}

func (s *Server) cancelAudienceImport(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceImports == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_IMPORTS_UNAVAILABLE", "Audience-import records are not configured.", nil)
		return
	}
	var input cancelAudienceImportRequest
	if err := httpx.DecodeJSON(w, r, 64<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The import cancellation request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	batch, err := s.deps.AudienceImports.Cancel(r.Context(), r.PathValue("id"), principal.User.ID, input.Reason, input.ExpectedVersion)
	switch {
	case errors.Is(err, importer.ErrImportNotFound):
		httpx.WriteError(w, r, http.StatusNotFound, "AUDIENCE_IMPORT_NOT_FOUND", "The audience import was not found.", nil)
	case errors.Is(err, importer.ErrImportConflict):
		httpx.WriteError(w, r, http.StatusConflict, "AUDIENCE_IMPORT_VERSION_CONFLICT", "The audience import changed; reload before cancelling.", nil)
	case err != nil:
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "AUDIENCE_IMPORT_CANCELLATION_REJECTED", "The audience import cancellation was rejected.", map[string]any{"detail": err.Error()})
	default:
		httpx.WriteJSON(w, http.StatusOK, batch)
	}
}

func (s *Server) previewAudienceImport(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_MULTIPART", "The import request must be multipart form data.", map[string]any{"detail": err.Error()})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "FILE_REQUIRED", "A CSV or XLSX file is required.", nil)
		return
	}
	defer file.Close()

	mapping := importer.ColumnMapping{
		MSISDN:  formOrDefault(r.MultipartForm, "msisdnColumn", "msisdn"),
		Country: formOrDefault(r.MultipartForm, "countryColumn", "country"),
		State:   formOrDefault(r.MultipartForm, "stateColumn", "state"),
		LGA:     formOrDefault(r.MultipartForm, "lgaColumn", "lga"),
		Age:     formOrDefault(r.MultipartForm, "ageColumn", "age"),
		Gender:  formOrDefault(r.MultipartForm, "genderColumn", "gender"),
	}
	options := importer.PreviewOptions{
		DefaultCountryISO2: strings.ToUpper(formOrDefault(r.MultipartForm, "defaultCountry", "NG")),
		MaxRows:            s.deps.MaxImportPreviewRows,
		Mapping:            mapping,
		Protector:          s.deps.MSISDNProtector,
		GeographyValidator: s.deps.Geography.Validate,
	}
	var result importer.PreviewResult
	if strings.EqualFold(filepath.Ext(header.Filename), ".xlsx") {
		mapping.Worksheet = formOrDefault(r.MultipartForm, "worksheet", "")
		options.Mapping = mapping
		result, err = importer.PreviewXLSX(r.Context(), file, header.Size, mapping.Worksheet, options)
	} else {
		result, err = importer.PreviewCSV(file, options)
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "IMPORT_PREVIEW_FAILED", "The audience file could not be previewed.", map[string]any{"detail": err.Error()})
		return
	}
	// Never return raw or reversible identifiers in a preview response.
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) resolveCampaignEvidence(ctx context.Context, current campaign.Campaign, input *campaign.TransitionInput) error {
	now := time.Now().UTC()
	verifyConsent := func() error {
		if s.deps.ConsentReviews == nil {
			return errors.New("consent review service is unavailable")
		}
		return s.deps.ConsentReviews.ValidateCampaignReview(ctx, current.ConsentReviewID, current.ID, current.OrganisationID, current.Transport.Channel, now)
	}
	verifySnapshot := func(identifier string) error {
		if s.deps.Snapshots == nil {
			return errors.New("snapshot service is unavailable")
		}
		snapshot, err := s.deps.Snapshots.Get(ctx, identifier)
		if err != nil {
			return err
		}
		if snapshot.CampaignID != current.ID {
			return errors.New("audience snapshot belongs to another campaign")
		}
		if snapshot.EligibleCount <= 0 || snapshot.EligibleCount > current.MaximumUniqueRecipients {
			return errors.New("audience snapshot exceeds campaign entitlement")
		}
		input.AudienceSnapshotID = snapshot.ID
		input.AudienceSnapshotHash = snapshot.SnapshotHash
		input.EligibleAudienceCount = snapshot.EligibleCount
		return nil
	}
	verifyMessage := func(identifier string, approvedRequired bool) error {
		if s.deps.Messages == nil {
			return errors.New("message service is unavailable")
		}
		version, err := s.deps.Messages.Get(ctx, identifier)
		if err != nil {
			return err
		}
		if version.CampaignID != current.ID {
			return errors.New("message version belongs to another campaign")
		}
		if approvedRequired && version.Status != message.StatusApproved {
			return errors.New("message version has not been approved")
		}
		if version.Type != message.TypeText {
			if s.deps.TrustedAssets == nil || strings.TrimSpace(version.Media.AssetID) == "" {
				return errors.New("approved media message is not bound to a trusted asset")
			}
			maximum := int64(0)
			if s.deps.ProviderCapabilities != nil && strings.TrimSpace(current.Transport.ProviderDefinitionID) != "" {
				definition, definitionErr := s.deps.ProviderCapabilities.Get(ctx, current.Transport.ProviderDefinitionID)
				if definitionErr != nil {
					return definitionErr
				}
				if definition.Version != current.Transport.ProviderDefinitionVersion {
					return errors.New("campaign provider capability version changed; material reapproval is required")
				}
				maximum = definition.MaximumAttachmentBytes
			}
			asset, assetErr := s.deps.TrustedAssets.ResolveClean(ctx, version.Media.AssetID, storage.AssetPurposeMessageMedia, maximum)
			if assetErr != nil {
				return assetErr
			}
			if asset.ObjectKey != version.Media.ObjectKey || asset.SHA256 != version.Media.SHA256 || asset.Size != version.Media.Size || asset.MediaType != version.Media.MediaType {
				return errors.New("approved message media no longer matches trusted asset evidence")
			}
		}
		input.MessageVersionID = version.ID
		input.MessageContentHash = version.ContentHash
		return nil
	}
	switch input.Action {
	case campaign.ActionApproveConsent:
		return verifyConsent()
	case campaign.ActionValidateAudience:
		return verifySnapshot(input.AudienceSnapshotID)
	case campaign.ActionSubmitMessage:
		return verifyMessage(input.MessageVersionID, false)
	case campaign.ActionApproveMessage:
		if current.MessageVersionID == "" {
			return errors.New("campaign has no submitted message version")
		}
		return verifyMessage(current.MessageVersionID, true)
	case campaign.ActionComplete:
		if s.deps.DeliveryMetrics == nil {
			return errors.New("delivery metrics service is unavailable")
		}
		metrics, err := s.deps.DeliveryMetrics.Get(ctx, current.ID)
		if err != nil {
			return err
		}
		if metrics.ActiveObligations() > 0 {
			return fmt.Errorf("campaign has %d active delivery obligations", metrics.ActiveObligations())
		}
		if current.EligibleAudienceCount > 0 && metrics.TotalAccounted() != current.EligibleAudienceCount {
			return fmt.Errorf("campaign metrics do not reconcile: expected %d, accounted %d", current.EligibleAudienceCount, metrics.TotalAccounted())
		}
		input.FailedCount = metrics.FailedTotal
		input.UnknownCount = metrics.UnknownTotal
		return nil
	case campaign.ActionApproveFinal, campaign.ActionStartDispatch, campaign.ActionResume:
		if err := verifyConsent(); err != nil {
			return err
		}
		if current.AudienceSnapshotID == "" {
			return errors.New("campaign has no validated audience snapshot")
		}
		if err := verifySnapshot(current.AudienceSnapshotID); err != nil {
			return err
		}
		if current.MessageVersionID == "" {
			return errors.New("campaign has no approved message version")
		}
		return verifyMessage(current.MessageVersionID, true)
	default:
		return nil
	}
}

type createMessageVersionRequest struct {
	Type         message.Type       `json:"type"`
	Body         string             `json:"body"`
	MediaAssetID string             `json:"mediaAssetId"`
	Links        []message.Link     `json:"links"`
	Variables    []message.Variable `json:"variables"`
}

func (s *Server) listMessageVersions(w http.ResponseWriter, r *http.Request) {
	if s.deps.Messages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "MESSAGE_SERVICE_UNAVAILABLE", "Message versioning is unavailable.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.Messages.ListByCampaignPage(r.Context(), r.PathValue("id"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, message.ErrInvalidMessageVersionCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The message-version page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, publicMessageVersions(page.Items), len(page.Items), page.NextCursor)
}

func (s *Server) createMessageVersion(w http.ResponseWriter, r *http.Request) {
	if s.deps.Messages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "MESSAGE_SERVICE_UNAVAILABLE", "Message versioning is unavailable.", nil)
		return
	}
	campaignEntity, err := s.deps.Campaigns.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if campaignEntity.Status != campaign.StatusAudienceValidated && campaignEntity.Status != campaign.StatusMessageReviewPending {
		httpx.WriteError(w, r, http.StatusConflict, "MESSAGE_VERSION_NOT_ALLOWED", "A message version can be created only after audience validation and before message approval.", nil)
		return
	}
	var input createMessageVersionRequest
	if err := httpx.DecodeJSON(w, r, 2<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The message-version request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if err := message.ValidateIdempotencyKey(idempotencyKey); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "IDEMPOTENCY_KEY_INVALID", "A valid Idempotency-Key header is required for message creation.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	created, err := s.deps.Messages.CreateDraft(r.Context(), message.Input{CampaignID: campaignEntity.ID, Type: input.Type, Body: input.Body, MediaAssetID: input.MediaAssetID, Links: input.Links, Variables: input.Variables, CreatedBy: principal.User.ID, IdempotencyKey: idempotencyKey})
	if errors.Is(err, message.ErrIdempotencyConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "The idempotency key was already used with different message content.", nil)
		return
	}
	if errors.Is(err, message.ErrDuplicateContent) {
		httpx.WriteError(w, r, http.StatusConflict, "MESSAGE_CONTENT_DUPLICATE", "Identical message content already exists for this campaign.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "MESSAGE_VERSION_INVALID", "The message version could not be created.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, publicMessageVersion(created))
}

type approveMessageVersionRequest struct {
	ExpectedContentHash string `json:"expectedContentHash"`
}

type previewMessageVersionRequest struct {
	Values        map[string]string `json:"values"`
	MaskSensitive *bool             `json:"maskSensitive,omitempty"`
}

func (s *Server) listTestRecipients(w http.ResponseWriter, r *http.Request) {
	if s.deps.TestMessages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "TEST_MESSAGE_UNAVAILABLE", "Test-message operations are not configured.", nil)
		return
	}
	request, err := httpx.ParsePage(r, 100, 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE", "The test-recipient page request is invalid.", nil)
		return
	}
	page, err := s.deps.TestMessages.ListRecipientsPage(r.Context(), request.Limit, request.Cursor)
	if errors.Is(err, testmessage.ErrInvalidRecipientCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The test-recipient page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}
func (s *Server) createTestRecipient(w http.ResponseWriter, r *http.Request) {
	if s.deps.TestMessages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "TEST_MESSAGE_UNAVAILABLE", "Test-message operations are not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	var input struct {
		Label  string `json:"label"`
		MSISDN string `json:"msisdn"`
		Reason string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The test recipient request is invalid.", nil)
		return
	}
	v, err := s.deps.TestMessages.CreateRecipient(r.Context(), input.Label, input.MSISDN, principal.User.ID, input.Reason)
	if errors.Is(err, testmessage.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "TEST_RECIPIENT_EXISTS", "That test MSISDN is already registered.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "TEST_RECIPIENT_INVALID", "The test recipient could not be created.", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, v)
}
func (s *Server) submitTestRecipient(w http.ResponseWriter, r *http.Request) {
	s.changeTestRecipient(w, r, "submit")
}
func (s *Server) decideTestRecipient(w http.ResponseWriter, r *http.Request) {
	s.changeTestRecipient(w, r, "decision")
}
func (s *Server) revokeTestRecipient(w http.ResponseWriter, r *http.Request) {
	s.changeTestRecipient(w, r, "revoke")
}
func (s *Server) changeTestRecipient(w http.ResponseWriter, r *http.Request, action string) {
	if s.deps.TestMessages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "TEST_MESSAGE_UNAVAILABLE", "Test-message operations are not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if action != "submit" && !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Reason          string `json:"reason"`
		Approve         bool   `json:"approve"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The test recipient decision is invalid.", nil)
		return
	}
	var v testmessage.Recipient
	var err error
	switch action {
	case "submit":
		v, err = s.deps.TestMessages.SubmitRecipient(r.Context(), r.PathValue("id"), principal.User.ID, input.Reason, input.ExpectedVersion)
	case "decision":
		v, err = s.deps.TestMessages.DecideRecipient(r.Context(), r.PathValue("id"), principal.User.ID, input.Reason, input.ExpectedVersion, input.Approve)
	default:
		v, err = s.deps.TestMessages.RevokeRecipient(r.Context(), r.PathValue("id"), principal.User.ID, input.Reason, input.ExpectedVersion)
	}
	if errors.Is(err, testmessage.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "TEST_RECIPIENT_CONFLICT", "The test recipient changed; reload and retry.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "TEST_RECIPIENT_TRANSITION_INVALID", "The requested transition is not allowed.", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}
func (s *Server) scheduleTestMessage(w http.ResponseWriter, r *http.Request) {
	if s.deps.TestMessages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "TEST_MESSAGE_UNAVAILABLE", "Test-message operations are not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	var input struct {
		MessageVersionID string            `json:"messageVersionId"`
		TestRecipientID  string            `json:"testRecipientId"`
		GatewayPoolID    string            `json:"gatewayPoolId"`
		SenderPoolID     string            `json:"senderPoolId"`
		Provider         string            `json:"provider"`
		Engine           string            `json:"engine"`
		SenderSessionID  string            `json:"senderSessionId"`
		VariableValues   map[string]string `json:"variableValues"`
		Reason           string            `json:"reason"`
		IdempotencyKey   string            `json:"idempotencyKey"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The test-message request is invalid.", nil)
		return
	}
	v, err := s.deps.TestMessages.Schedule(r.Context(), r.PathValue("id"), input.MessageVersionID, input.TestRecipientID, input.GatewayPoolID, input.SenderPoolID, input.Provider, input.Engine, input.SenderSessionID, principal.User.ID, input.Reason, input.IdempotencyKey, input.VariableValues)
	if errors.Is(err, testmessage.ErrRecipientNotActive) {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "TEST_RECIPIENT_NOT_APPROVED", "Only approved active test recipients may receive test messages.", nil)
		return
	}
	if errors.Is(err, testmessage.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "TEST_MESSAGE_IDEMPOTENCY_CONFLICT", "The idempotency key was reused with different test-send details.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "TEST_MESSAGE_INVALID", "The test message could not be scheduled.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, v)
}
func (s *Server) listTestMessages(w http.ResponseWriter, r *http.Request) {
	if s.deps.TestMessages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "TEST_MESSAGE_UNAVAILABLE", "Test-message operations are not configured.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.TestMessages.ListSendsPage(r.Context(), r.PathValue("id"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, testmessage.ErrInvalidSendCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The test-message send page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}
func (s *Server) getTestMessage(w http.ResponseWriter, r *http.Request) {
	if s.deps.TestMessages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "TEST_MESSAGE_UNAVAILABLE", "Test-message operations are not configured.", nil)
		return
	}
	v, err := s.deps.TestMessages.GetSend(r.Context(), r.PathValue("id"))
	if errors.Is(err, testmessage.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "TEST_MESSAGE_NOT_FOUND", "The test message was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) previewMessageVersion(w http.ResponseWriter, r *http.Request) {
	if s.deps.Messages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "MESSAGE_SERVICE_UNAVAILABLE", "Message versioning is unavailable.", nil)
		return
	}
	var input previewMessageVersionRequest
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The preview request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	maskSensitive := true
	if input.MaskSensitive != nil {
		maskSensitive = *input.MaskSensitive
	}
	result, err := s.deps.Messages.Preview(r.Context(), r.PathValue("id"), message.RenderInput{Values: input.Values, MaskSensitive: maskSensitive})
	if errors.Is(err, message.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "MESSAGE_VERSION_NOT_FOUND", "The message version was not found.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "MESSAGE_PREVIEW_INVALID", "The message preview could not be rendered.", map[string]any{"detail": err.Error(), "result": result})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) approveMessageVersion(w http.ResponseWriter, r *http.Request) {
	if s.deps.Messages == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "MESSAGE_SERVICE_UNAVAILABLE", "Message versioning is unavailable.", nil)
		return
	}
	var input approveMessageVersionRequest
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The approval request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	approved, err := s.deps.Messages.Approve(r.Context(), r.PathValue("id"), principal.User.ID, input.ExpectedContentHash)
	if errors.Is(err, message.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "MESSAGE_VERSION_NOT_FOUND", "The message version was not found.", nil)
		return
	}
	if errors.Is(err, message.ErrApprovalStale) {
		httpx.WriteError(w, r, http.StatusConflict, "MESSAGE_VERSION_STALE", "The message content changed; reload before approval.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "MESSAGE_APPROVAL_REJECTED", "The message version could not be approved.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, publicMessageVersion(approved))
}

func (s *Server) createAudienceSnapshot(w http.ResponseWriter, r *http.Request) {
	if s.deps.Snapshots == nil || s.deps.Cohorts == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SNAPSHOT_SERVICE_UNAVAILABLE", "Audience snapshots are unavailable.", nil)
		return
	}
	campaignEntity, err := s.deps.Campaigns.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if campaignEntity.Status != campaign.StatusAudienceBuilding {
		httpx.WriteError(w, r, http.StatusConflict, "SNAPSHOT_NOT_ALLOWED", "A snapshot can be materialised only while the campaign audience is building.", nil)
		return
	}
	var input segment.CreateInput
	if err := httpx.DecodeJSON(w, r, 8<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The snapshot request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	input.CampaignID = campaignEntity.ID
	input.CreatedBy = principal.User.ID
	asOf := time.Now().UTC()
	consentPolicyVersion, configurationVersion, evidenceErr := s.resolveAudienceSnapshotEvidence(r.Context(), campaignEntity, asOf)
	if evidenceErr != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SNAPSHOT_GOVERNANCE_EVIDENCE_UNAVAILABLE", "Authoritative consent and configuration evidence could not be frozen.", map[string]any{"detail": evidenceErr.Error()})
		return
	}
	input.ConsentPolicyVersion = consentPolicyVersion
	input.ConfigurationVersion = configurationVersion
	if err := input.Definition.ValidateForPermissions(s.deps.Registry, principal.User.HasPermission); err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SEGMENT_INVALID", "The snapshot definition is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	limit := int(campaignEntity.MaximumUniqueRecipients)
	if limit <= 0 || limit > 100_000 {
		limit = 100_000
	}
	members, err := s.deps.Cohorts.Materialise(r.Context(), input.Definition, cohort.EligibilityContext{
		OrganisationID: campaignEntity.OrganisationID, PurposeID: campaignEntity.PurposeID, Channel: "WHATSAPP", AsOf: asOf,
	}, principal.User.HasPermission, limit)
	if errors.Is(err, cohort.ErrCohortTooLarge) {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_TOO_LARGE", "The eligible cohort exceeds the synchronous snapshot limit.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_MATERIALISATION_FAILED", "The cohort could not be materialised.", map[string]any{"detail": err.Error()})
		return
	}
	if len(members) == 0 {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_EMPTY", "The governed cohort contains no eligible contacts.", nil)
		return
	}
	if evidenceErr := s.revalidateAudienceSnapshotEvidence(r.Context(), campaignEntity, asOf, consentPolicyVersion, configurationVersion); evidenceErr != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SNAPSHOT_GOVERNANCE_EVIDENCE_CHANGED", "Consent or configuration evidence changed or is unavailable. Re-estimate the audience before creating a snapshot.", map[string]any{"detail": evidenceErr.Error()})
		return
	}
	input.Members = members
	created, err := s.deps.Snapshots.Create(r.Context(), input)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SNAPSHOT_FAILED", "The audience snapshot could not be materialised.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, created)
}

type materialiseAudienceSnapshotRequest struct {
	Definition        audiencefilter.Group `json:"definition"`
	SegmentID         string               `json:"segmentId,omitempty"`
	DefinitionVersion int64                `json:"definitionVersion"`
	AsOf              *time.Time           `json:"asOf,omitempty"`
	Limit             int                  `json:"limit,omitempty"`
}

func (s *Server) materialiseAudienceSnapshot(w http.ResponseWriter, r *http.Request) {
	if s.deps.Cohorts == nil || s.deps.Snapshots == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "COHORT_EXECUTION_UNAVAILABLE", "Cohort materialisation is unavailable.", nil)
		return
	}
	campaignEntity, err := s.deps.Campaigns.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if campaignEntity.Status != campaign.StatusAudienceBuilding {
		httpx.WriteError(w, r, http.StatusConflict, "SNAPSHOT_NOT_ALLOWED", "A snapshot can be materialised only while the campaign audience is building.", nil)
		return
	}
	var input materialiseAudienceSnapshotRequest
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The materialisation request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	asOf := time.Now().UTC()
	if input.AsOf != nil {
		asOf = input.AsOf.UTC()
	}
	consentPolicyVersion, configurationVersion, evidenceErr := s.resolveAudienceSnapshotEvidence(r.Context(), campaignEntity, asOf)
	if evidenceErr != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SNAPSHOT_GOVERNANCE_EVIDENCE_UNAVAILABLE", "Authoritative consent and configuration evidence could not be frozen.", map[string]any{"detail": evidenceErr.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	members, err := s.deps.Cohorts.Materialise(r.Context(), input.Definition, cohort.EligibilityContext{OrganisationID: campaignEntity.OrganisationID, PurposeID: campaignEntity.PurposeID, Channel: "WHATSAPP", AsOf: asOf}, principal.User.HasPermission, input.Limit)
	if errors.Is(err, cohort.ErrCohortTooLarge) {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_TOO_LARGE", "The eligible cohort exceeds the configured materialisation limit.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_MATERIALISATION_FAILED", "The cohort could not be materialised.", map[string]any{"detail": err.Error()})
		return
	}
	if int64(len(members)) > campaignEntity.MaximumUniqueRecipients {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_EXCEEDS_ENTITLEMENT", "The eligible cohort exceeds the campaign recipient entitlement.", map[string]any{"eligibleCount": len(members), "maximumUniqueRecipients": campaignEntity.MaximumUniqueRecipients})
		return
	}
	if evidenceErr := s.revalidateAudienceSnapshotEvidence(r.Context(), campaignEntity, asOf, consentPolicyVersion, configurationVersion); evidenceErr != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SNAPSHOT_GOVERNANCE_EVIDENCE_CHANGED", "Consent or configuration evidence changed or is unavailable. Re-estimate the audience before creating a snapshot.", map[string]any{"detail": evidenceErr.Error()})
		return
	}
	created, err := s.deps.Snapshots.Create(r.Context(), segment.CreateInput{
		CampaignID: campaignEntity.ID, SegmentID: strings.TrimSpace(input.SegmentID),
		Definition: input.Definition, DefinitionVersion: input.DefinitionVersion,
		ConsentPolicyVersion: consentPolicyVersion, ConfigurationVersion: configurationVersion,
		CreatedBy: principal.User.ID, Members: members,
	})
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SNAPSHOT_FAILED", "The audience snapshot could not be materialised.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, created)
}

type scheduleAudienceMaterialisationRequest struct {
	Definition        audiencefilter.Group `json:"definition"`
	SegmentID         string               `json:"segmentId,omitempty"`
	DefinitionVersion int64                `json:"definitionVersion"`
	EstimateID        string               `json:"estimateId"`
}

func (s *Server) scheduleAudienceMaterialisation(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceMaterialisations == nil || s.deps.CohortEstimates == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_MATERIALISATION_UNAVAILABLE", "Asynchronous audience materialisation is unavailable.", nil)
		return
	}
	entity, err := s.deps.Campaigns.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if entity.Status != campaign.StatusAudienceBuilding {
		httpx.WriteError(w, r, http.StatusConflict, "MATERIALISATION_NOT_ALLOWED", "Audience materialisation can be scheduled only while the campaign audience is building.", nil)
		return
	}
	var input scheduleAudienceMaterialisationRequest
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The materialisation request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, ok := identity.PrincipalFromContext(r.Context())
	if !ok || strings.TrimSpace(principal.User.ID) == "" {
		httpx.WriteError(w, r, http.StatusUnauthorized, "AUTH_REQUIRED", "Authentication is required.", nil)
		return
	}
	segmentID := strings.TrimSpace(input.SegmentID)
	definition := input.Definition
	definitionVersion := input.DefinitionVersion
	if segmentID != "" {
		if s.deps.SegmentDefinitions == nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, "SEGMENT_SERVICE_UNAVAILABLE", "Saved segments are unavailable.", nil)
			return
		}
		saved, loadErr := s.deps.SegmentDefinitions.Get(r.Context(), segmentID)
		if errors.Is(loadErr, segment.ErrDefinitionNotFound) {
			httpx.WriteError(w, r, http.StatusNotFound, "SEGMENT_NOT_FOUND", "The saved segment was not found.", nil)
			return
		}
		if loadErr != nil {
			s.internalError(w, r, loadErr)
			return
		}
		if saved.OrganisationID != entity.OrganisationID || saved.Status != segment.StatusActive {
			httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SEGMENT_NOT_ELIGIBLE", "The saved segment is not active for this campaign organisation.", nil)
			return
		}
		definition = saved.Definition
		definitionVersion = saved.Version
	} else if definitionVersion <= 0 {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "DEFINITION_VERSION_REQUIRED", "An inline definition version is required.", nil)
		return
	}
	if s.deps.FilterDefinitions != nil {
		if err := s.deps.FilterDefinitions.Refresh(r.Context()); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	if err := definition.ValidateForPermissions(s.deps.Registry, principal.User.HasPermission); err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_VALIDATION_FAILED", "The cohort definition failed validation.", map[string]any{"detail": err.Error()})
		return
	}
	estimateID := strings.TrimSpace(input.EstimateID)
	if estimateID == "" {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_ESTIMATE_REQUIRED", "A completed durable cohort estimate is required before audience materialisation can be scheduled.", nil)
		return
	}
	estimateRecord, estimateErr := s.deps.CohortEstimates.Get(r.Context(), estimateID)
	if errors.Is(estimateErr, cohort.ErrEstimateNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "COHORT_ESTIMATE_NOT_FOUND", "The durable cohort estimate was not found.", nil)
		return
	}
	if estimateErr != nil {
		s.internalError(w, r, estimateErr)
		return
	}
	eligibility, consentPolicyVersion, configurationVersion, expectedCount, evidenceErr := resolveMaterialisationEstimateEvidence(estimateRecord, entity, definition)
	if evidenceErr != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "COHORT_ESTIMATE_NOT_ELIGIBLE_FOR_MATERIALISATION", "The durable cohort estimate cannot authorise this audience materialisation.", map[string]any{"detail": evidenceErr.Error()})
		return
	}
	job, err := s.deps.AudienceMaterialisations.Schedule(r.Context(), materialisation.ScheduleMaterialisation{
		CampaignID: entity.ID, SegmentID: segmentID, Definition: definition, DefinitionVersion: definitionVersion,
		Eligibility: eligibility, ConsentPolicyVersion: consentPolicyVersion, ConfigurationVersion: configurationVersion,
		RequestedBy: principal.User.ID, ExpectedCount: expectedCount,
	})
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "MATERIALISATION_SCHEDULE_FAILED", "The audience materialisation could not be scheduled.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, job)
}
func (s *Server) listAudienceMaterialisations(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceMaterialisations == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_MATERIALISATION_UNAVAILABLE", "Audience materialisation is unavailable.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 200)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 200.", nil)
		return
	}
	page, err := s.deps.AudienceMaterialisations.ListPage(r.Context(), r.PathValue("id"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, materialisation.ErrInvalidMaterialisationCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The audience-materialisation page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}
func (s *Server) getAudienceMaterialisation(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceMaterialisations == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_MATERIALISATION_UNAVAILABLE", "Audience materialisation is unavailable.", nil)
		return
	}
	item, err := s.deps.AudienceMaterialisations.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, materialisation.ErrMaterialisationNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "MATERIALISATION_NOT_FOUND", "The audience materialisation was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

type cancelAudienceMaterialisationRequest struct {
	ExpectedVersion int64  `json:"expectedVersion"`
	Reason          string `json:"reason"`
}

func (s *Server) cancelAudienceMaterialisation(w http.ResponseWriter, r *http.Request) {
	if s.deps.AudienceMaterialisations == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AUDIENCE_MATERIALISATION_UNAVAILABLE", "Audience materialisation is unavailable.", nil)
		return
	}
	var input cancelAudienceMaterialisationRequest
	if err := httpx.DecodeJSON(w, r, 64<<10, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The cancellation request is invalid.", nil)
		return
	}
	if strings.TrimSpace(input.Reason) == "" {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "REASON_REQUIRED", "A cancellation reason is required.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	item, err := s.deps.AudienceMaterialisations.Cancel(r.Context(), r.PathValue("id"), principal.User.ID, input.Reason, input.ExpectedVersion)
	if errors.Is(err, materialisation.ErrMaterialisationConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "MATERIALISATION_CONFLICT", "The materialisation changed or can no longer be cancelled.", nil)
		return
	}
	if errors.Is(err, materialisation.ErrMaterialisationNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "MATERIALISATION_NOT_FOUND", "The audience materialisation was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

func (s *Server) getAudienceSnapshotOverlap(w http.ResponseWriter, r *http.Request) {
	if s.deps.Snapshots == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SNAPSHOT_SERVICE_UNAVAILABLE", "Audience snapshots are unavailable.", nil)
		return
	}
	result, err := s.deps.Snapshots.Overlap(r.Context(), r.URL.Query().Get("leftId"), r.URL.Query().Get("rightId"))
	if errors.Is(err, segment.ErrSnapshotNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "One or both audience snapshots were not found.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "SNAPSHOT_OVERLAP_INVALID", "The audience snapshot overlap could not be calculated.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) getAudienceSnapshot(w http.ResponseWriter, r *http.Request) {
	if s.deps.Snapshots == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SNAPSHOT_SERVICE_UNAVAILABLE", "Audience snapshots are unavailable.", nil)
		return
	}
	value, err := s.deps.Snapshots.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, segment.ErrSnapshotNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "The audience snapshot was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) getCampaignMetrics(w http.ResponseWriter, r *http.Request) {
	if s.deps.DeliveryMetrics == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "METRICS_SERVICE_UNAVAILABLE", "Campaign metrics are unavailable.", nil)
		return
	}
	value, err := s.deps.DeliveryMetrics.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, delivery.ErrMetricsNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_METRICS_NOT_FOUND", "Campaign metrics were not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

type releaseCampaignRequest struct {
	ExpectedVersion int64
}

func (s *Server) releaseCampaignAudience(w http.ResponseWriter, r *http.Request) {
	if s.deps.Releases == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "RELEASE_SERVICE_UNAVAILABLE", "Campaign audience release is unavailable.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		s.deps.Identity.RecordStepUpRequired(r.Context(), principal.User.ID, "campaign.release", authenticationAttempt(r, principal.User.Email))
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Recent multi-factor verification is required to release campaign recipients.", nil)
		return
	}
	var input releaseCampaignRequest
	if !decodeStrictJSON(w, r, &input) {
		return
	}
	if input.ExpectedVersion <= 0 {
		httpx.WriteError(w, r, http.StatusBadRequest, "EXPECTED_VERSION_REQUIRED", "Expected campaign version is required.", nil)
		return
	}
	result, err := s.deps.Releases.ReleaseGuarded(r.Context(), r.PathValue("id"), input.ExpectedVersion)
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if errors.Is(err, orchestration.ErrReleaseConflict) || errors.Is(err, orchestration.ErrEntitlementExceeded) {
		httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_RELEASE_CONFLICT", "The campaign release evidence or entitlement no longer matches the approved campaign.", map[string]any{"detail": err.Error()})
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "CAMPAIGN_RELEASE_REJECTED", "The campaign audience could not be released.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) getCampaignExecutionPlan(w http.ResponseWriter, r *http.Request) {
	if s.deps.Execution == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "EXECUTION_SERVICE_UNAVAILABLE", "Campaign execution planning is unavailable.", nil)
		return
	}
	value, err := s.deps.Execution.Plan(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "EXECUTION_PLAN_REJECTED", "The campaign execution plan could not be produced.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) reallocateDispatchShard(w http.ResponseWriter, r *http.Request) {
	if s.deps.ShardReallocations == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SHARD_REALLOCATION_UNAVAILABLE", "Dispatch-shard reallocation is not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	var input struct {
		TargetSenderPoolID string `json:"targetSenderPoolId"`
		Reason             string `json:"reason"`
		EvidenceReference  string `json:"evidenceReference"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The reallocation request is invalid.", nil)
		return
	}
	value, err := s.deps.ShardReallocations.Reallocate(r.Context(), r.PathValue("id"), input.TargetSenderPoolID, principal.User.ID, input.Reason, input.EvidenceReference)
	if errors.Is(err, execution.ErrReallocationUnsafe) {
		httpx.WriteError(w, r, http.StatusConflict, "SHARD_REALLOCATION_UNSAFE", "The shard contains submitted, terminal or actively leased work and cannot be reallocated.", nil)
		return
	}
	if errors.Is(err, execution.ErrReallocationInvalid) || errors.Is(err, execution.ErrReallocationConflict) {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "SHARD_REALLOCATION_INVALID", "The requested pool movement is not permitted by the approved routing plan.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) listDispatchShardReallocations(w http.ResponseWriter, r *http.Request) {
	if s.deps.ShardReallocations == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "SHARD_REALLOCATION_UNAVAILABLE", "Dispatch-shard reallocation is not configured.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.ShardReallocations.ListPage(r.Context(), r.PathValue("id"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, execution.ErrInvalidReallocationCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The shard-reallocation page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

func (s *Server) getCampaignExecutionForecast(w http.ResponseWriter, r *http.Request) {
	if s.deps.Execution == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "EXECUTION_SERVICE_UNAVAILABLE", "Campaign execution forecasting is unavailable.", nil)
		return
	}
	value, err := s.deps.Execution.Forecast(r.Context(), r.PathValue("id"))
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "EXECUTION_FORECAST_REJECTED", "The campaign execution forecast could not be produced.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

type campaignExecutionRequest struct {
	ExpectedVersion int64  `json:"expectedVersion"`
	Reason          string `json:"reason"`
}

func (s *Server) executeCampaignAction(w http.ResponseWriter, r *http.Request) {
	if s.deps.Execution == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "EXECUTION_SERVICE_UNAVAILABLE", "Campaign execution control is unavailable.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "STEP_UP_REQUIRED", "Recent multi-factor verification is required for campaign execution controls.", nil)
		return
	}
	var input campaignExecutionRequest
	if !decodeStrictJSON(w, r, &input) {
		return
	}
	if input.ExpectedVersion <= 0 {
		httpx.WriteError(w, r, http.StatusBadRequest, "EXPECTED_VERSION_REQUIRED", "Expected campaign version is required.", nil)
		return
	}
	id, action := r.PathValue("id"), strings.ToLower(strings.TrimSpace(r.PathValue("action")))
	actor := principal.User.ID
	switch action {
	case "start":
		entity, plan, err := s.deps.Execution.Start(r.Context(), id, actor, input.Reason, input.ExpectedVersion)
		if err != nil {
			httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_START_REJECTED", "Campaign dispatch could not start.", map[string]any{"detail": err.Error(), "plan": plan})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"campaign": entity, "plan": plan})
	case "pause":
		entity, err := s.deps.Execution.Pause(r.Context(), id, actor, input.Reason, input.ExpectedVersion)
		if err != nil {
			httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_PAUSE_REJECTED", "Campaign could not be paused.", map[string]any{"detail": err.Error()})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, entity)
	case "resume":
		entity, plan, err := s.deps.Execution.Resume(r.Context(), id, actor, input.Reason, input.ExpectedVersion)
		if err != nil {
			httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_RESUME_REJECTED", "Campaign could not resume.", map[string]any{"detail": err.Error(), "plan": plan})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"campaign": entity, "plan": plan})
	case "cancel":
		entity, err := s.deps.Execution.Cancel(r.Context(), id, actor, input.Reason, input.ExpectedVersion)
		if err != nil {
			httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_CANCEL_REJECTED", "Campaign could not be cancelled.", map[string]any{"detail": err.Error()})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, entity)
	case "complete":
		entity, assessment, err := s.deps.Execution.AssessAndComplete(r.Context(), id, actor, input.ExpectedVersion)
		if err != nil {
			httpx.WriteError(w, r, http.StatusConflict, "CAMPAIGN_COMPLETION_REJECTED", "Campaign completion could not be recorded.", map[string]any{"detail": err.Error(), "assessment": assessment})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"campaign": entity, "assessment": assessment})
	default:
		httpx.WriteError(w, r, http.StatusNotFound, "EXECUTION_ACTION_NOT_FOUND", "The campaign execution action was not found.", nil)
	}
}

func authorisedForCampaignAction(user identity.User, action campaign.Action) bool {
	switch action {
	case campaign.ActionApproveConsent, campaign.ActionApproveMessage, campaign.ActionApproveCommercial,
		campaign.ActionApproveFinal:
		return user.HasPermission("campaign.approve")
	case campaign.ActionStartDispatch, campaign.ActionPause, campaign.ActionResume,
		campaign.ActionCancel, campaign.ActionComplete:
		return user.HasPermission("campaign.operate")
	default:
		return user.HasPermission("campaign.write")
	}
}

func readiness(ok bool) string {
	if ok {
		return "ok"
	}
	return "unavailable"
}

func formOrDefault(form *multipart.Form, key, fallback string) string {
	values := form.Value[key]
	if len(values) == 0 || strings.TrimSpace(values[0]) == "" {
		return fallback
	}
	return strings.TrimSpace(values[0])
}

func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if requestID == "" || len(requestID) > 128 {
			generated, err := id.New()
			if err != nil {
				requestID = fmt.Sprintf("fallback-%d", time.Now().UnixNano())
			} else {
				requestID = generated
			}
		}
		w.Header().Set("X-Request-ID", requestID)
		next.ServeHTTP(w, r.WithContext(httpx.WithRequestID(r.Context(), requestID)))
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.logger.Error("panic recovered", "requestId", httpx.RequestID(r.Context()), "panic", recovered, "stack", string(debug.Stack()))
				httpx.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "An unexpected error occurred.", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type responseRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *responseRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *responseRecorder) Write(payload []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(payload)
	r.bytes += n
	return n, err
}

func (s *Server) requestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &responseRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		s.logger.Info("http request",
			"requestId", httpx.RequestID(r.Context()),
			"method", r.Method,
			"path", r.URL.Path,
			"status", recorder.status,
			"bytes", recorder.bytes,
			"duration", time.Since(started),
		)
	})
}

func (s *Server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Error("request failed", "requestId", httpx.RequestID(r.Context()), "error", err)
	httpx.WriteError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "The request could not be completed.", nil)
}

// Ensure compile-time JSON use remains explicit for future streaming endpoints.
var _ = json.Valid

func (s *Server) listInboundReplies(w http.ResponseWriter, r *http.Request) {
	if s.deps.InboundReplies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "INBOUND_REPLIES_UNAVAILABLE", "Inbound reply operations are not configured.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.InboundReplies.ListPage(r.Context(), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if err != nil {
		if errors.Is(err, inbound.ErrInvalidReplyCursor) {
			httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The inbound-reply page cursor is invalid.", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	// Use an explicit allowlist, not a partially redacted inbound.Reply:
	// a future persistence/audit field must never accidentally become public
	// through this broad inbound.read work-queue endpoint.
	items := inboundReplyListViews(page.Items)
	httpx.WriteList(w, http.StatusOK, items, len(items), page.NextCursor)
}

func (s *Server) getInboundReplyContent(w http.ResponseWriter, r *http.Request) {
	if s.deps.InboundReplies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "INBOUND_REPLIES_UNAVAILABLE", "Inbound reply operations are not configured.", nil)
		return
	}
	principal, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "Authentication is required.", nil)
		return
	}
	item, err := s.deps.InboundReplies.Reveal(r.Context(), r.PathValue("id"), principal.User.ID, httpx.RequestID(r.Context()))
	if errors.Is(err, inbound.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "INBOUND_REPLY_NOT_FOUND", "The inbound reply was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if item.ContentRedactedAt != nil {
		httpx.WriteError(w, r, http.StatusGone, "INBOUND_CONTENT_REDACTED", "The reply content has been redacted under retention policy.", nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": item.ID, "messageText": item.MessageText, "fingerprint": item.MessageFingerprint, "retainUntil": item.ContentRetainUntil, "legalHold": item.LegalHold})
}

func (s *Server) runInboundReplyRetentionSweep(w http.ResponseWriter, r *http.Request) {
	if s.deps.InboundReplies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "INBOUND_REPLIES_UNAVAILABLE", "Inbound reply operations are not configured.", nil)
		return
	}
	principal, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "Authentication is required.", nil)
		return
	}
	count, err := s.deps.InboundReplies.RedactExpiredAudited(r.Context(), principal.User.ID, httpx.RequestID(r.Context()))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"redacted": count})
}

func (s *Server) setInboundReplyLegalHold(w http.ResponseWriter, r *http.Request) {
	if s.deps.InboundReplies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "INBOUND_REPLIES_UNAVAILABLE", "Inbound reply operations are not configured.", nil)
		return
	}
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		LegalHold       bool   `json:"legalHold"`
		Reason          string `json:"reason"`
	}
	if !decodeStrictJSON(w, r, &input) {
		return
	}
	principal, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "Authentication is required.", nil)
		return
	}
	item, err := s.deps.InboundReplies.SetLegalHold(r.Context(), r.PathValue("id"), input.ExpectedVersion, input.LegalHold, input.Reason, principal.User.ID, httpx.RequestID(r.Context()))
	if errors.Is(err, inbound.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "INBOUND_REPLY_NOT_FOUND", "The inbound reply was not found.", nil)
		return
	}
	if errors.Is(err, inbound.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "INBOUND_REPLY_CONFLICT", "The inbound reply changed before the legal-hold action was saved.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "INBOUND_LEGAL_HOLD_INVALID", err.Error(), nil)
		return
	}
	// Mutation receipts preserve the new version without returning retained
	// message content or unrelated private case notes.
	httpx.WriteJSON(w, http.StatusOK, inboundReplyMetadataView(item))
}

func (s *Server) reviewInboundReply(w http.ResponseWriter, r *http.Request) {
	if s.deps.InboundReplies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "INBOUND_REPLIES_UNAVAILABLE", "Inbound reply operations are not configured.", nil)
		return
	}
	var input struct {
		ExpectedVersion  int64                  `json:"expectedVersion"`
		Classification   inbound.Classification `json:"classification"`
		Escalated        bool                   `json:"escalated"`
		EscalationReason string                 `json:"escalationReason"`
	}
	if !decodeStrictJSON(w, r, &input) {
		return
	}
	principal, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "Authentication is required.", nil)
		return
	}
	item, err := s.deps.InboundReplies.Review(r.Context(), r.PathValue("id"), input.ExpectedVersion, input.Classification, input.Escalated, input.EscalationReason, principal.User.ID)
	if errors.Is(err, inbound.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "INBOUND_REPLY_NOT_FOUND", "The inbound reply was not found.", nil)
		return
	}
	if errors.Is(err, inbound.ErrConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "INBOUND_REPLY_CONFLICT", "The inbound reply changed before this review was saved.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "INBOUND_REPLY_INVALID", err.Error(), nil)
		return
	}
	// Even an inbound.review caller is not implicitly authorised to receive
	// plaintext or privacy-admin legal-hold narratives in a mutation receipt.
	httpx.WriteJSON(w, http.StatusOK, inboundReplyMetadataView(item))
}

func (s *Server) getCampaignInboundMetrics(w http.ResponseWriter, r *http.Request) {
	if s.deps.InboundReplies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "INBOUND_REPLIES_UNAVAILABLE", "Inbound reply operations are not configured.", nil)
		return
	}
	value, err := s.deps.InboundReplies.Summary(r.Context(), r.PathValue("id"))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) listSenderPacingPolicies(w http.ResponseWriter, r *http.Request) {
	if s.deps.PacingPolicies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "PACING_POLICY_UNAVAILABLE", "Sender pacing policy administration is not configured.", nil)
		return
	}
	request, err := httpx.ParsePage(r, 100, 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE", "The pacing-policy page request is invalid.", nil)
		return
	}
	page, err := s.deps.PacingPolicies.ListPage(r.Context(), request.Limit, request.Cursor)
	if errors.Is(err, sender.ErrInvalidPacingListCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The pacing-policy page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}

func (s *Server) createSenderPacingPolicy(w http.ResponseWriter, r *http.Request) {
	if s.deps.PacingPolicies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "PACING_POLICY_UNAVAILABLE", "Sender pacing policy administration is not configured.", nil)
		return
	}
	var input sender.PacingPolicy
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The pacing policy request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	value, err := s.deps.PacingPolicies.CreateDraft(r.Context(), input, principal.User.ID, input.Reason)
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "PACING_POLICY_INVALID", "The pacing policy could not be created.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, value)
}

func (s *Server) submitSenderPacingPolicy(w http.ResponseWriter, r *http.Request) {
	if s.deps.PacingPolicies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "PACING_POLICY_UNAVAILABLE", "Sender pacing policy administration is not configured.", nil)
		return
	}
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Reason          string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The pacing policy submission is invalid.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	value, err := s.deps.PacingPolicies.Submit(r.Context(), r.PathValue("id"), input.ExpectedVersion, principal.User.ID, input.Reason)
	if errors.Is(err, sender.ErrPacingConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "PACING_POLICY_CONFLICT", "The pacing policy changed; reload before submitting.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "PACING_POLICY_INVALID", "The pacing policy submission was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) decideSenderPacingPolicy(w http.ResponseWriter, r *http.Request) {
	if s.deps.PacingPolicies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "PACING_POLICY_UNAVAILABLE", "Sender pacing policy administration is not configured.", nil)
		return
	}
	var input struct {
		ExpectedVersion int64  `json:"expectedVersion"`
		Approve         bool   `json:"approve"`
		Reason          string `json:"reason"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The pacing policy decision is invalid.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	value, err := s.deps.PacingPolicies.Decide(r.Context(), r.PathValue("id"), input.ExpectedVersion, input.Approve, principal.User.ID, input.Reason)
	if errors.Is(err, sender.ErrPacingConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "PACING_POLICY_CONFLICT", "The pacing policy changed; reload before deciding.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "PACING_POLICY_INVALID", "The pacing policy decision was rejected.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) resolveSenderPacingPolicy(w http.ResponseWriter, r *http.Request) {
	if s.deps.PacingPolicies == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "PACING_POLICY_UNAVAILABLE", "Sender pacing policy administration is not configured.", nil)
		return
	}
	var input struct {
		Scopes []sender.PacingScopeRef `json:"scopes"`
		At     *time.Time              `json:"at,omitempty"`
	}
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The pacing policy resolution request is invalid.", nil)
		return
	}
	at := time.Now().UTC()
	if input.At != nil {
		at = input.At.UTC()
	}
	value, err := s.deps.PacingPolicies.Resolve(r.Context(), input.Scopes, at)
	if errors.Is(err, sender.ErrPacingNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "PACING_POLICY_NOT_FOUND", "No active pacing policy matched the requested scope hierarchy.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}

func (s *Server) listCampaignRoutingPlans(w http.ResponseWriter, r *http.Request) {
	if s.deps.RoutingPlans == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ROUTING_PLAN_UNAVAILABLE", "Campaign routing-plan administration is not configured.", nil)
		return
	}
	limit, err := optionalPositiveIntQuery(r, "limit", 500)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_LIMIT", "The page limit must be between 1 and 500.", nil)
		return
	}
	page, err := s.deps.RoutingPlans.ListByCampaignPage(r.Context(), r.PathValue("id"), limit, strings.TrimSpace(r.URL.Query().Get("cursor")))
	if errors.Is(err, execution.ErrInvalidRoutingPlanCursor) {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_PAGE_CURSOR", "The routing-plan page cursor is invalid.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteList(w, http.StatusOK, page.Items, len(page.Items), page.NextCursor)
}
func (s *Server) createCampaignRoutingPlan(w http.ResponseWriter, r *http.Request) {
	if s.deps.RoutingPlans == nil || s.deps.Campaigns == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ROUTING_PLAN_UNAVAILABLE", "Campaign routing-plan administration is not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	campaignID := id.CanonicalUUID(r.PathValue("id"))
	if !id.IsUUID(campaignID) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	entity, err := s.deps.Campaigns.Get(r.Context(), campaignID)
	if errors.Is(err, campaign.ErrNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "CAMPAIGN_NOT_FOUND", "The campaign was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if entity.Transport.Provider == campaign.ProviderOpenWA {
		httpx.WriteError(w, r, http.StatusConflict, "ROUTING_PLAN_DIRECT_CREATE_DISABLED", "OpenWA capacity must be created from the server-derived capacity-hold workflow.", nil)
		return
	}
	var input execution.RoutingPlan
	if err := httpx.DecodeJSON(w, r, 1<<20, &input); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_JSON", "The routing plan request is invalid.", map[string]any{"detail": err.Error()})
		return
	}
	input.CampaignID = r.PathValue("id")
	value, err := s.deps.RoutingPlans.CreateApproved(r.Context(), input, principal.User.ID)
	if errors.Is(err, execution.ErrCapacityOverbooked) {
		httpx.WriteError(w, r, http.StatusConflict, "ROUTING_CAPACITY_OVERBOOKED", "The requested sender-pool capacity is already reserved.", nil)
		return
	}
	if err != nil {
		httpx.WriteError(w, r, http.StatusUnprocessableEntity, "ROUTING_PLAN_INVALID", "The routing plan could not be approved.", map[string]any{"detail": err.Error()})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, value)
}
func (s *Server) getCampaignRoutingPlan(w http.ResponseWriter, r *http.Request) {
	if s.deps.RoutingPlans == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ROUTING_PLAN_UNAVAILABLE", "Campaign routing-plan administration is not configured.", nil)
		return
	}
	value, err := s.deps.RoutingPlans.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, execution.ErrRoutingPlanNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "ROUTING_PLAN_NOT_FOUND", "The routing plan was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, value)
}
func (s *Server) listRoutingPlanReservations(w http.ResponseWriter, r *http.Request) {
	if s.deps.RoutingPlans == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ROUTING_PLAN_UNAVAILABLE", "Campaign routing-plan administration is not configured.", nil)
		return
	}
	values, err := s.deps.RoutingPlans.Reservations(r.Context(), r.PathValue("id"))
	if errors.Is(err, execution.ErrRoutingPlanNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "ROUTING_PLAN_NOT_FOUND", "The routing plan was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteListAuto(w, http.StatusOK, values)
}

func (s *Server) getRoutingPlanPoolReport(w http.ResponseWriter, r *http.Request) {
	if s.deps.RoutingPlans == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ROUTING_PLAN_UNAVAILABLE", "Campaign routing-plan administration is not configured.", nil)
		return
	}
	values, err := s.deps.RoutingPlans.PoolReport(r.Context(), r.PathValue("id"))
	if errors.Is(err, execution.ErrRoutingPlanNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "ROUTING_PLAN_NOT_FOUND", "The routing plan was not found.", nil)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	httpx.WriteListAuto(w, http.StatusOK, values)
}

func (s *Server) releaseRoutingPlanReservations(w http.ResponseWriter, r *http.Request) {
	if s.deps.RoutingPlans == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "ROUTING_PLAN_UNAVAILABLE", "Campaign routing-plan administration is not configured.", nil)
		return
	}
	principal, _ := identity.PrincipalFromContext(r.Context())
	if !identity.StepUpSatisfied(principal.Session, time.Now().UTC(), 10*time.Minute) {
		httpx.WriteError(w, r, http.StatusForbidden, "MFA_STEP_UP_REQUIRED", "Recent MFA verification is required.", nil)
		return
	}
	if err := s.deps.RoutingPlans.Release(r.Context(), r.PathValue("id"), principal.User.ID); errors.Is(err, execution.ErrRoutingPlanNotFound) {
		httpx.WriteError(w, r, http.StatusNotFound, "ROUTING_PLAN_NOT_FOUND", "The routing plan or active reservations were not found.", nil)
		return
	} else if errors.Is(err, execution.ErrRoutingPlanConflict) {
		httpx.WriteError(w, r, http.StatusConflict, "ROUTING_RESERVATIONS_IN_USE", "Reservations cannot be released while the campaign is dispatching or paused.", nil)
		return
	} else if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
