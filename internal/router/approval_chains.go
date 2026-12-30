package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainhttp"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"

	"github.com/alvor-technologies/iag-contract-management/internal/app"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// PermConfirmMoneyApprovalChains confirms a change someone else drafted to a
// chain that moves money. Auth grants it to Finance's senior groups.
const PermConfirmMoneyApprovalChains = "finance.confirm_money_approval_chains"

// mountStoredChains serves the platform chain store's HTTP API when
// APPROVAL_CHAINS_FROM_DB is on, and reports whether it did.
//
// It is mounted twice, because both addresses are in use:
//
//   - /v1/governance/approval-chains…: where the Contracts desk has always read
//     and edited the chains;
//   - /v1/approval-chains… and /v1/admin/approval-chains…: the path every other
//     service serves to the iag-admin "Approval chains" screen.
//
// Reading needs a signed-in user. Everything under /admin needs
// contracts.manage_approval_chains, and drafting is checked against what this
// service can actually route (see validateDraft).
func mountStoredChains(mvc *app.MVC, root *gin.RouterGroup, gov *gin.RouterGroup) bool {
	st := mvc.Governance.ChainStore()
	if st == nil {
		return false
	}
	h := &chainhttp.Handlers{
		Store: st,
		ActorID: func(c *gin.Context) string {
			a := models.GovActorFromSession(mvc.Model.SessionFromRequest(c.Request.Context()))
			return a.Email
		},
		MayConfirmMoney: func(c *gin.Context) bool {
			return mvc.Model.HasPermissionCtx(c.Request.Context(), PermConfirmMoneyApprovalChains)
		},
	}
	signedIn := func(c *gin.Context) {
		a := models.GovActorFromSession(mvc.Model.SessionFromRequest(c.Request.Context()))
		if a.Anonymous() {
			views.WriteError(c.Writer, models.ErrUnauthorized)
			c.Abort()
		}
	}
	manage := func(c *gin.Context) {
		if err := mvc.Model.RequirePermissionCtx(c.Request.Context(), models.PermManageApprovalChains); err != nil {
			views.WriteError(c.Writer, err)
			c.Abort()
		}
	}
	for _, grp := range []*gin.RouterGroup{gov, root} {
		h.MountRead(grp.Group("", signedIn))
		admin := grp.Group("", signedIn, manage, validateDraft)
		h.MountAdmin(admin)
	}
	return true
}

// validateDraft is group middleware: it checks PUT (draft) requests only, and refuses a draft this service cannot route, before the chain
// store saves it. The store checks that the chain is well formed and that
// required desks stay; the rules below are this service's own and are the ones
// the stored-matrix API has always enforced (ValidateGovChain): the chain's
// terminal label is fixed, it keeps its minimum number of desks, every desk
// names a permission this service knows, no desk is value-banded, and the
// payment chain keeps its Payment Authorization desk. A record's stage list is
// fixed when it is raised, so desks that engage only on an amount, or that a
// record may skip, cannot be honoured and are refused.
func validateDraft(c *gin.Context) {
	if c.Request.Method != http.MethodPut {
		c.Next()
		return
	}
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "The chain could not be read."})
		return
	}
	var body struct {
		chainstore.Definition
		Note string `json:"note"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "The chain could not be read: " + err.Error()})
		return
	}
	key := strings.TrimSpace(c.Param("chain"))
	if models.IsRequestChainKey(key) {
		// Request chains follow their own rules: the record's position is read
		// from its status string, so the desks' status labels must stay
		// distinct, and the CEO-style skip-ahead is allowed where the chain says.
		if strings.TrimSpace(body.TerminalLabel) == "" {
			body.TerminalLabel = models.RequestTerminal
		}
		if err := models.ValidateRequestChainDef(body.Definition); err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": strings.TrimPrefix(err.Error(), "invalid approval chain: ")})
			return
		}
		out, _ := json.Marshal(body)
		c.Request.Body = io.NopCloser(bytes.NewReader(out))
		c.Request.ContentLength = int64(len(out))
		c.Next()
		return
	}
	if strings.TrimSpace(body.TerminalLabel) == "" {
		// The terminal label is fixed per chain; a draft that leaves it out
		// means "as it is".
		if cur, ok := models.GovernanceChain(key); ok {
			body.TerminalLabel = cur.TerminalLabel
		}
	}
	chain := models.GovApprovalChain{
		ChainKey: key, Label: body.Label, TerminalLabel: body.TerminalLabel,
		NoSuccessiveApprover: body.NoSuccessiveApprover,
	}
	for _, d := range body.Desks {
		if d.Skippable {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"error": "Desk \"" + d.Key + "\" is marked skippable: governance records walk every desk of their chain."})
			return
		}
		chain.Desks = append(chain.Desks, models.GovApprovalDesk{
			Desk: d.Key, Label: d.Label, RolePatterns: d.RolePatterns, Groups: d.Groups,
			RequiredPerm: d.RequiredPerm, MinValue: int64(d.MinValue), AllowRequester: d.AllowRequester,
		})
		if d.MinValue != 0 {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "Desk \"" + d.Key + "\": value bands are not supported on governance chains."})
			return
		}
	}
	if err := models.ValidateGovChain(models.NormalizeGovChain(chain)); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": strings.TrimPrefix(err.Error(), "invalid approval chain: ")})
		return
	}
	out, _ := json.Marshal(body)
	c.Request.Body = io.NopCloser(bytes.NewReader(out))
	c.Request.ContentLength = int64(len(out))
	c.Next()
}
