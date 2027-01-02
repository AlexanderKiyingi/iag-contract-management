package router

import (
	"context"
	"log/slog"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"

	platformmw "github.com/alvor-technologies/iag-platform-go/middleware"

	"github.com/alvor-technologies/iag-contract-management/internal/app"
	"github.com/alvor-technologies/iag-contract-management/internal/config"
	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/middleware"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
	"github.com/alvor-technologies/iag-contract-management/internal/platformauth"
	"github.com/alvor-technologies/iag-contract-management/internal/realtime"
)

// New builds the Gin HTTP engine with all API routes under /v1.
// Pre-cutover the routes were mounted at both "" and "/v1"; post-cutover
// /v1 is the single canonical prefix the gateway expects.
func New(
	cfg config.Config,
	pg *persistence.Postgres,
	verifier *platformauth.Verifier,
	contractors middleware.ContractorLookup,
	bus *events.Bus,
) *gin.Engine {
	if cfg.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}

	mvc := app.NewMVC(cfg, pg, bus)
	hub := realtime.NewHub(mvc.Model)

	// Cross-instance workspace refreshes. A mutation served by one instance has
	// to refresh sockets held by all of them; without Redis the push reaches
	// only this instance's sessions, which is correct for a single replica and
	// quietly incomplete for more. A bad or unreachable URL degrades to that
	// same single-instance behaviour rather than stopping the service.
	var notifier middleware.WorkspaceNotifier
	if cfg.RedisURL != "" {
		if opt, err := redis.ParseURL(cfg.RedisURL); err != nil {
			slog.Warn("invalid REDIS_URL; workspace pushes stay per-instance", "err", err)
		} else {
			bridge := realtime.NewNudgeBridge(redis.NewClient(opt), hub)
			go bridge.RunSubscriber(context.Background())
			notifier = bridge
			slog.Info("cross-instance workspace refresh enabled (redis)")
		}
	}

	r := gin.New()
	// Trust only the upstream proxies operators explicitly listed. Without
	// this Gin would either trust all proxies (older default) or trust none
	// (newer default) — both wrong for "behind the platform gateway".
	if len(cfg.TrustedProxies) > 0 {
		_ = r.SetTrustedProxies(cfg.TrustedProxies)
	} else {
		_ = r.SetTrustedProxies(nil)
	}

	r.Use(otelgin.Middleware(cfg.ServiceName))
	r.Use(platformmw.RequestID())
	r.Use(middleware.GinRecovery())
	r.Use(middleware.GinSecurityHeaders())
	r.Use(middleware.GinCORS(cfg))
	r.Use(middleware.GinBodyLimit(cfg.MaxBodyBytes))
	if cfg.RequestTimeout > 0 {
		r.Use(middleware.GinTimeout(cfg.RequestTimeout))
	}
	// Auth runs BEFORE the rate limiter so an unauthenticated flood cannot
	// fill the limiter's per-IP map and amplify the small leak there.
	r.Use(middleware.GinPlatformAuth(verifier, contractors, mvc.Model))
	r.Use(middleware.GinRateLimit(cfg.RateLimitPerMin))
	r.Use(middleware.RequestAudit(pg))
	// Push the updated workspace to live WS clients after any successful mutation.
	r.Use(middleware.GinBroadcastWorkspace(hub, notifier))
	// Request log runs last so handler-applied status codes are visible.
	r.Use(middleware.GinLogger())

	wrap := gin.WrapF
	// Root probes match other platform services (/ready) for gateway upstream
	// checks and Railway healthchecks. Canonical API paths remain under /v1.
	r.GET("/health", wrap(mvc.Health.Check))
	r.GET("/health/live", wrap(mvc.Health.Live))
	r.GET("/health/ready", wrap(mvc.Health.Ready))
	r.GET("/ready", wrap(mvc.Health.Ready))

	registerRoutes(r.Group("/v1"), mvc, hub)
	return r
}

func registerRoutes(g *gin.RouterGroup, mvc *app.MVC, hub *realtime.Hub) {
	wrap := gin.WrapF

	g.GET("/health", wrap(mvc.Health.Check))
	g.GET("/health/live", wrap(mvc.Health.Live))
	g.GET("/health/ready", wrap(mvc.Health.Ready))

	// Workspace live stream (progressive enhancement; UI falls back to polling).
	g.GET("/ws/workspace", wrap(hub.ServeWS))

	// Session is the only auth surface this service exposes; login/refresh/logout
	// live on the platform authentication service at /api/v1/authentication/oauth/token.
	g.GET("/bootstrap", wrap(mvc.Auth.Bootstrap))
	g.GET("/auth/session", wrap(mvc.Auth.Session))

	// Workspace snapshot
	g.GET("/workspace", wrap(mvc.Workspace.Get))
	g.PUT("/workspace", wrap(mvc.Workspace.Put))

	// Frontend store snapshot
	g.GET("/frontend", wrap(mvc.Frontend.Get))
	g.PUT("/frontend", wrap(mvc.Frontend.Put))

	// Contracts
	g.GET("/contracts", wrap(mvc.Contracts.List))
	g.POST("/contracts", wrap(mvc.Contracts.Create))
	g.GET("/contracts/:no", wrap(mvc.Contracts.Get))
	g.PATCH("/contracts/:no", wrap(mvc.Contracts.Patch))
	g.PUT("/contracts/:no", wrap(mvc.Contracts.Patch))
	g.DELETE("/contracts/:no", wrap(mvc.Contracts.Delete))

	// Governance contracts (the contract-lifecycle domain behind the Contract
	// Governance UI) — modeled separately from the zone-works contracts above.
	gov := g.Group("/governance")
	gov.GET("/contracts", wrap(mvc.Governance.ListContracts))
	gov.POST("/contracts", wrap(mvc.Governance.CreateContract))
	gov.POST("/contracts/republish", wrap(mvc.Governance.RepublishContracts))
	gov.GET("/contracts/:id", wrap(mvc.Governance.GetContract))
	gov.PATCH("/contracts/:id", wrap(mvc.Governance.PatchContract))
	gov.PUT("/contracts/:id", wrap(mvc.Governance.PatchContract))
	gov.DELETE("/contracts/:id", wrap(mvc.Governance.DeleteContract))
	gov.GET("/contracts/:id/milestones", wrap(mvc.Governance.ListMilestones))
	gov.POST("/contracts/:id/milestones", wrap(mvc.Governance.CreateMilestone))
	// Portfolio-wide milestones (one round-trip; avoids per-contract fan-out).
	gov.GET("/milestones", wrap(mvc.Governance.ListAllMilestones))
	// Server-computed nav badge counts for the governance UI.
	gov.GET("/counts", wrap(mvc.Governance.Counts))
	gov.PATCH("/milestones/:id", wrap(mvc.Governance.PatchMilestone))
	gov.PUT("/milestones/:id", wrap(mvc.Governance.PatchMilestone))
	gov.DELETE("/milestones/:id", wrap(mvc.Governance.DeleteMilestone))

	// Phase 2: milestone payments + contract variations (multi-stage workflows).
	gov.POST("/milestones/:id/payment", wrap(mvc.Governance.CreatePayment))
	gov.GET("/payments", wrap(mvc.Governance.ListPayments))
	gov.GET("/payments/:id", wrap(mvc.Governance.GetPayment))
	gov.PATCH("/payments/:id", wrap(mvc.Governance.PatchPayment))
	gov.POST("/payments/:id/advance", wrap(mvc.Governance.AdvancePayment))
	gov.GET("/contracts/:id/variations", wrap(mvc.Governance.ListVariations))
	gov.POST("/contracts/:id/variations", wrap(mvc.Governance.CreateVariation))
	gov.GET("/variations", wrap(mvc.Governance.ListAllVariations))
	gov.GET("/variations/:id", wrap(mvc.Governance.GetVariation))
	gov.PATCH("/variations/:id", wrap(mvc.Governance.PatchVariation))
	gov.POST("/variations/:id/advance", wrap(mvc.Governance.AdvanceVariation))
	gov.POST("/variations/:id/reject", wrap(mvc.Governance.RejectVariation))

	// Phase 3: requisitions, obligations, approval rules, templates, clauses,
	// budgets, closeout.
	gov.GET("/requisitions", wrap(mvc.Governance.ListRequisitions))
	gov.POST("/requisitions", wrap(mvc.Governance.CreateRequisition))
	gov.GET("/requisitions/:id", wrap(mvc.Governance.GetRequisition))
	gov.PATCH("/requisitions/:id", wrap(mvc.Governance.PatchRequisition))
	gov.POST("/requisitions/:id/advance", wrap(mvc.Governance.AdvanceRequisition))
	gov.POST("/requisitions/:id/reject", wrap(mvc.Governance.RejectRequisition))
	gov.POST("/requisitions/:id/convert", wrap(mvc.Governance.ConvertRequisition))

	// Requests: general, payment (IPC), oral-payment and equipment / vehicle
	// requests, addressed by reference (GREQ-0022). Reading is always on; every
	// write answers 409 until REQUESTS_ON_PLATFORM is on (the ERP approves them
	// until the switch-over).
	gov.GET("/requests", wrap(mvc.Governance.ListRequests))
	gov.POST("/requests", wrap(mvc.Governance.CreateRequest))
	gov.GET("/requests/meta", wrap(mvc.Governance.RequestsMeta))
	gov.GET("/requests/:ref", wrap(mvc.Governance.GetRequest))
	gov.PATCH("/requests/:ref", wrap(mvc.Governance.PatchRequest))
	gov.GET("/requests/:ref/history", wrap(mvc.Governance.RequestHistory))
	gov.POST("/requests/:ref/submit", wrap(mvc.Governance.SubmitRequest))
	gov.POST("/requests/:ref/approve", wrap(mvc.Governance.ApproveRequest))
	gov.POST("/requests/:ref/pay", wrap(mvc.Governance.PayRequest))
	gov.POST("/requests/:ref/reject", wrap(mvc.Governance.RejectRequest))
	gov.POST("/requests/:ref/amend", wrap(mvc.Governance.AmendRequest))
	gov.POST("/requests/:ref/cancel", wrap(mvc.Governance.CancelRequest))
	gov.POST("/requests/:ref/issue", wrap(mvc.Governance.IssueRequest))
	gov.POST("/requests/:ref/return", wrap(mvc.Governance.ReturnRequest))

	gov.GET("/obligations", wrap(mvc.Governance.ListObligations))
	gov.GET("/contracts/:id/obligations", wrap(mvc.Governance.ListContractObligations))
	gov.POST("/contracts/:id/obligations", wrap(mvc.Governance.CreateObligation))
	gov.PATCH("/obligations/:id", wrap(mvc.Governance.PatchObligation))
	gov.DELETE("/obligations/:id", wrap(mvc.Governance.DeleteObligation))

	gov.GET("/approval-rules", wrap(mvc.Governance.ListApprovalRules))
	gov.GET("/approval-rules/resolve", wrap(mvc.Governance.ResolveApprovalRoute))
	gov.POST("/approval-rules", wrap(mvc.Governance.UpsertApprovalRule))
	gov.DELETE("/approval-rules/:id", wrap(mvc.Governance.DeleteApprovalRule))

	// Approval desk matrix (migration 026): per-stage role patterns and
	// permissions for the payment / variation / requisition chains.
	//
	// With APPROVAL_CHAINS_FROM_DB on, the platform chain store serves the same
	// URLs instead (versions, draft then confirm, history) — see
	// approval_chains.go. The routes below are the switch-off behaviour.
	if !mountStoredChains(mvc, g, gov) {
		gov.GET("/approval-chains", wrap(mvc.Governance.ListApprovalChains))
		gov.POST("/approval-chains/reload", wrap(mvc.Governance.ReloadApprovalChains))
		gov.GET("/approval-chains/:chain", wrap(mvc.Governance.GetApprovalChain))
		gov.PUT("/approval-chains/:chain", wrap(mvc.Governance.PutApprovalChain))
	}

	gov.GET("/templates", wrap(mvc.Governance.ListTemplates))
	gov.POST("/templates", wrap(mvc.Governance.UpsertTemplate))
	gov.DELETE("/templates/:id", wrap(mvc.Governance.DeleteTemplate))

	gov.GET("/clauses", wrap(mvc.Governance.ListClauses))
	gov.POST("/clauses", wrap(mvc.Governance.UpsertClause))
	gov.DELETE("/clauses/:id", wrap(mvc.Governance.DeleteClause))

	gov.GET("/budgets", wrap(mvc.Governance.ListBudgets))
	gov.POST("/budgets", wrap(mvc.Governance.UpsertBudget))
	gov.PATCH("/budgets/:code", wrap(mvc.Governance.PatchBudget))
	gov.DELETE("/budgets/:code", wrap(mvc.Governance.DeleteBudget))
	gov.POST("/budgets/:code/close", wrap(mvc.Governance.CloseBudget))
	gov.POST("/budgets/:code/reopen", wrap(mvc.Governance.ReopenBudget))

	gov.GET("/contracts/:id/closeout", wrap(mvc.Governance.GetCloseout))
	gov.PUT("/contracts/:id/closeout", wrap(mvc.Governance.UpsertCloseout))
	gov.POST("/contracts/:id/retention/release", wrap(mvc.Governance.ReleaseRetention))

	// Zone-works milestone governance profiles + per-contract execution trackers.
	gov.GET("/milestone-profiles/:id", wrap(mvc.Governance.GetMilestoneProfile))
	gov.PUT("/milestone-profiles/:id", wrap(mvc.Governance.PutMilestoneProfile))
	gov.GET("/execution/:contractNo", wrap(mvc.Governance.GetExecutionTracker))
	gov.PUT("/execution/:contractNo", wrap(mvc.Governance.PutExecutionTracker))

	// Document uploads (S3-compatible object storage; presigned URLs).
	gov.POST("/contracts/:id/documents/presign", wrap(mvc.Governance.PresignContractDoc))
	gov.POST("/contracts/:id/documents", wrap(mvc.Governance.AddContractDoc))
	gov.DELETE("/contracts/:id/documents/:docId", wrap(mvc.Governance.DeleteContractDoc))
	gov.GET("/documents/url", wrap(mvc.Governance.PresignDownloadDoc))

	// Contractor portal: read-only, always scoped to the caller's linked
	// contractor (no module permission required — access is by ownership).
	gov.GET("/portal/me", wrap(mvc.Governance.PortalMe))
	gov.GET("/portal/contracts", wrap(mvc.Governance.PortalContracts))
	gov.GET("/portal/contracts/:id", wrap(mvc.Governance.PortalContract))
	gov.GET("/portal/contracts/:id/milestones", wrap(mvc.Governance.PortalMilestones))
	gov.GET("/portal/contracts/:id/variations", wrap(mvc.Governance.PortalVariations))
	gov.GET("/portal/contracts/:id/reports", wrap(mvc.Governance.PortalReports))
	gov.GET("/portal/contracts/:id/documents/:docId/url", wrap(mvc.Governance.PortalDocURL))

	// Monthly report (MR): contractors, per-period progress reports, IPC
	// valuations, and the executive-summary rollup.
	gov.GET("/contractors", wrap(mvc.Governance.ListContractors))
	gov.GET("/supplier-parties", wrap(mvc.Governance.ListSupplierParties))
	gov.POST("/contractors", wrap(mvc.Governance.CreateContractor))
	gov.GET("/contractors/:id", wrap(mvc.Governance.GetContractor))
	gov.PATCH("/contractors/:id", wrap(mvc.Governance.PatchContractor))
	gov.DELETE("/contractors/:id", wrap(mvc.Governance.DeleteContractor))

	// Project managers — governed dropdown source for the contract form.
	// HR's working staff, for picking a contract's manager.
	gov.GET("/people", wrap(mvc.Governance.ListPeople))
	gov.GET("/project-managers", wrap(mvc.Governance.ListProjectManagers))
	gov.POST("/project-managers", wrap(mvc.Governance.CreateProjectManager))
	gov.DELETE("/project-managers/:id", wrap(mvc.Governance.DeleteProjectManager))

	gov.GET("/contracts/:id/reports", wrap(mvc.Governance.ListContractReports))
	gov.PUT("/contracts/:id/reports", wrap(mvc.Governance.UpsertContractReport))
	gov.GET("/reports", wrap(mvc.Governance.ListReportsByPeriod))
	gov.DELETE("/reports/:id", wrap(mvc.Governance.DeleteReport))

	gov.GET("/valuations", wrap(mvc.Governance.ListValuations))
	gov.POST("/valuations", wrap(mvc.Governance.CreateValuation))
	gov.GET("/valuations/:id", wrap(mvc.Governance.GetValuation))
	gov.PATCH("/valuations/:id", wrap(mvc.Governance.UpdateValuation))
	gov.DELETE("/valuations/:id", wrap(mvc.Governance.DeleteValuation))

	gov.GET("/challenges", wrap(mvc.Governance.ListChallenges))
	gov.POST("/challenges", wrap(mvc.Governance.CreateChallenge))
	gov.GET("/challenges/:id", wrap(mvc.Governance.GetChallenge))
	gov.PATCH("/challenges/:id", wrap(mvc.Governance.UpdateChallenge))
	gov.DELETE("/challenges/:id", wrap(mvc.Governance.DeleteChallenge))

	// Failures the contracts desk hit, shown on its Audit log instead of as pop-ups.
	gov.GET("/client-errors", wrap(mvc.Governance.ListClientErrors))
	gov.POST("/client-errors", wrap(mvc.Governance.RecordClientError))

	gov.GET("/action-items", wrap(mvc.Governance.ListActionItems))
	gov.POST("/action-items", wrap(mvc.Governance.CreateActionItem))
	gov.GET("/action-items/:id", wrap(mvc.Governance.GetActionItem))
	gov.PATCH("/action-items/:id", wrap(mvc.Governance.UpdateActionItem))
	gov.DELETE("/action-items/:id", wrap(mvc.Governance.DeleteActionItem))

	gov.GET("/summary", wrap(mvc.Governance.MonthlySummaryReport))

	// Coffee supply (off-take) contracts — a commodity contract domain distinct
	// from the construction-oriented governance contracts above. Reuses contracts.*
	// permissions.
	g.GET("/supply-contracts", wrap(mvc.Supply.List))
	g.POST("/supply-contracts", wrap(mvc.Supply.Create))
	g.GET("/supply-contracts/:id", wrap(mvc.Supply.Get))
	g.POST("/supply-contracts/:id/sign", wrap(mvc.Supply.Sign))

	// Zones
	g.GET("/zones", wrap(mvc.WsRes.ListZones))
	g.POST("/zones", wrap(mvc.WsRes.CreateZone))
	g.GET("/zones/:code", wrap(mvc.WsRes.GetZone))
	g.PATCH("/zones/:code", wrap(mvc.WsRes.PatchZone))
	g.DELETE("/zones/:code", wrap(mvc.WsRes.DeleteZone))

	// Engineers
	g.GET("/engineers", wrap(mvc.WsRes.ListEngineers))
	g.GET("/engineers/:id", wrap(mvc.WsRes.GetEngineer))
	g.POST("/engineers", wrap(mvc.WsRes.CreateEngineer))
	g.PATCH("/engineers/:id", wrap(mvc.WsRes.PatchEngineer))
	g.DELETE("/engineers/:id", wrap(mvc.WsRes.DeleteEngineer))

	// Users
	g.GET("/users", wrap(mvc.WsRes.ListUsers))
	g.GET("/users/:id", wrap(mvc.WsRes.GetUser))
	g.POST("/users", wrap(mvc.WsRes.CreateUser))
	g.PATCH("/users/:id", wrap(mvc.WsRes.PatchUser))
	g.DELETE("/users/:id", wrap(mvc.WsRes.DeleteUser))

	// Milestones
	g.GET("/milestones", wrap(mvc.FeRes.ListMilestones))
	g.POST("/milestones", wrap(mvc.FeRes.CreateMilestone))
	g.GET("/milestones/:id", wrap(mvc.FeRes.GetMilestone))
	g.PATCH("/milestones/:id", wrap(mvc.FeRes.PatchMilestone))
	g.DELETE("/milestones/:id", wrap(mvc.FeRes.DeleteMilestone))

	// Materials
	g.GET("/materials", wrap(mvc.FeRes.ListMaterials))
	g.POST("/materials", wrap(mvc.FeRes.CreateMaterial))
	g.PATCH("/materials/:id", wrap(mvc.FeRes.PatchMaterial))
	g.DELETE("/materials/:id", wrap(mvc.FeRes.DeleteMaterial))

	// Tasks (projects + tasks)
	g.GET("/projects", wrap(mvc.FeRes.ListProjects))
	g.POST("/projects", wrap(mvc.FeRes.CreateProject))
	g.PATCH("/projects/:index", wrap(mvc.FeRes.PatchProject))
	g.DELETE("/projects/:index", wrap(mvc.FeRes.DeleteProject))
	g.POST("/projects/:index/tasks", wrap(mvc.FeRes.CreateTask))
	g.PATCH("/projects/:index/tasks/:taskId", wrap(mvc.FeRes.PatchTask))
	g.DELETE("/projects/:index/tasks/:taskId", wrap(mvc.FeRes.DeleteTask))

	// Permissions
	g.GET("/permissions/catalog", wrap(mvc.Permissions.Catalog))
	g.GET("/permissions/builtin", wrap(mvc.Permissions.Builtin))
	g.GET("/permissions/me", wrap(mvc.Permissions.Me))
	g.POST("/permissions/check", wrap(mvc.Permissions.Check))
	g.GET("/permissions/users/:id", wrap(mvc.Permissions.UserPermissions))

	// Custom roles (workspace-local; advisory metadata only after cutover)
	g.GET("/roles", wrap(mvc.FeRes.ListRoles))
	g.POST("/roles", wrap(mvc.FeRes.CreateRole))
	g.GET("/roles/:id", wrap(mvc.FeRes.GetRole))
	g.PATCH("/roles/:id", wrap(mvc.FeRes.PatchRole))
	g.DELETE("/roles/:id", wrap(mvc.FeRes.DeleteRole))

	// Audit log
	g.GET("/audit", wrap(mvc.FeRes.ListAudit))
	g.POST("/audit", wrap(mvc.FeRes.AppendAudit))
	g.GET("/audit/:id", wrap(mvc.FeRes.GetAudit))

	// HTTP request audit (platform admin)
	g.GET("/admin/audit-logs", wrap(mvc.Admin.ListAPIAuditLogs))
	g.GET("/admin/monitoring/summary", wrap(mvc.Admin.MonitoringSummary))
	g.GET("/admin/monitoring/activity", wrap(mvc.Admin.MonitoringActivity))
	g.GET("/admin/settings", wrap(mvc.Admin.SettingsHandler(mvc.Config)))

	// Help
	g.GET("/assistance", wrap(mvc.FeRes.ListAssistance))
	g.POST("/assistance", wrap(mvc.FeRes.PostAssistance))

	// Profile & uploads
	g.PATCH("/profile", wrap(mvc.FeRes.PatchProfile))
	g.GET("/profile/photo", wrap(mvc.Uploads.GetProfile))
	g.PUT("/profile/photo", wrap(mvc.FeRes.PutProfilePhoto))
	g.DELETE("/profile/photo", wrap(mvc.FeRes.DeleteProfilePhoto))
	g.POST("/uploads/profile", wrap(mvc.Uploads.UploadProfile))

	// Insights
	g.PUT("/insights/scan", wrap(mvc.FeRes.PutAiScan))

	// Reports
	g.GET("/exports/contracts.csv", wrap(mvc.Exports.ExportContractsCSV))
	g.GET("/exports/monthly-report.xlsx", wrap(mvc.Governance.ExportMonthlyReportXLSX))
	// MR workbook import (HTTP counterpart of the import-mr CLI).
	gov.POST("/import/monthly-report.xlsx", wrap(mvc.Governance.ImportMonthlyReport))
}
