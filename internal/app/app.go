package app

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/chat"
	"github.com/alvor-technologies/iag-contract-management/internal/config"
	"github.com/alvor-technologies/iag-contract-management/internal/controllers"
	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/hr"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
	"github.com/alvor-technologies/iag-platform-go/objstore"
)

// MVC wires model, view, and controller layers.
type MVC struct {
	Config      config.Config
	Model       *models.Store
	Postgres    *persistence.Postgres
	Health      *controllers.HealthController
	Auth        *controllers.AuthController
	Workspace   *controllers.WorkspaceController
	WsRes       *controllers.WorkspaceResourcesController
	Frontend    *controllers.FrontendController
	FeRes       *controllers.FrontendResourcesController
	Contracts   *controllers.ContractController
	Governance  *controllers.GovernanceController
	Supply      *controllers.SupplyContractController
	Permissions *controllers.PermissionsController
	Uploads     *controllers.UploadsController
	Exports     *controllers.ExportsController
	Admin       *controllers.AdminController
}

// loadApprovalChains installs the stored governance desk matrix. A failure is
// logged and the service keeps the built-in matrix, which is identical to the
// migration-026 seed and equally strict (every stage requires its permission)
// — never an any-role fallback.
func loadApprovalChains(gs *persistence.GovStore) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := gs.LoadApprovalChains(ctx); err != nil {
		slog.Error("governance approval matrix: load failed; enforcing the built-in seed matrix until POST /v1/governance/approval-chains/reload succeeds",
			"error", err)
		return
	}
	slog.Info("governance approval matrix loaded", "chains", len(models.GovernanceChains()))
}

// useStoredApprovalChains moves the governance chains onto the platform chain
// store. A chain store that cannot start would leave approvals on a matrix
// nobody is editing any more, so the service refuses to start instead.
func useStoredApprovalChains(gs *persistence.GovStore) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := gs.UseChainStore(ctx); err != nil {
		slog.Error("approval chains: cannot start the stored chains (APPROVAL_CHAINS_FROM_DB)", "error", err)
		os.Exit(1)
	}
	slog.Info("approval chains: stored chains on (APPROVAL_CHAINS_FROM_DB)")
}

// pinOpenRequests pins the requests still being approved that came from the ERP
// with no chain version to the active one, so a later chain change leaves them
// alone. A failure is logged: each request is also pinned when first acted on.
func pinOpenRequests(gs *persistence.GovStore) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n, err := gs.PinOpenRequests(ctx)
	if err != nil {
		slog.Warn("requests: could not pin the open requests to their chain version; each is pinned when first acted on", "error", err)
		return
	}
	slog.Info("requests: on the platform (REQUESTS_ON_PLATFORM)", "pinned", n)
}

// NewMVC wires the dependency graph from a pre-opened Postgres pool. The
// caller owns the pool's lifecycle.
func NewMVC(cfg config.Config, pg *persistence.Postgres, bus *events.Bus) *MVC {
	store := buildStoreFrom(cfg, pg)
	health := controllers.NewHealthController(pg)
	govStore := persistence.NewGovStore(pg.Pool)
	loadApprovalChains(govStore)
	if cfg.ApprovalChainsFromDB {
		useStoredApprovalChains(govStore)
	}
	mvc := &MVC{
		Config:    cfg,
		Model:     store,
		Postgres:  pg,
		Health:    health,
		Auth:      controllers.NewAuthController(store, cfg),
		Workspace: controllers.NewWorkspaceController(store),
		WsRes:     controllers.NewWorkspaceResourcesController(store),
		Frontend:  controllers.NewFrontendController(store),
		FeRes:     controllers.NewFrontendResourcesController(store, bus),
		Contracts: controllers.NewContractController(store, bus),
		Governance: controllers.NewGovernanceController(
			store, govStore, bus,
			objstore.New(cfg.S3.Endpoint, cfg.S3.Region, cfg.S3.Bucket, cfg.S3.AccessKey, cfg.S3.SecretKey, cfg.S3.UseSSL),
			chat.New(cfg),
		),
		Supply:      controllers.NewSupplyContractController(store, persistence.NewSupplyStore(pg.Pool)),
		Permissions: controllers.NewPermissionsController(store),
		Uploads:     controllers.NewUploadsController(store),
		Exports:     controllers.NewExportsController(store),
		Admin:       controllers.NewAdminController(store, pg, bus),
	}
	mvc.Governance.UseRequests(cfg.RequestsOnPlatform)
	if cfg.RequestsOnPlatform {
		pinOpenRequests(govStore)
	}
	mvc.Governance.UseDirectory(hr.New(cfg.UpstreamERP, cfg.AuthTokenURL, cfg.ServiceClientID, cfg.ServiceClientSecret))
	return mvc
}
