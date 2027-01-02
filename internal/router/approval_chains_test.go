package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/alvor-technologies/iag-contract-management/internal/app"
	"github.com/alvor-technologies/iag-contract-management/internal/config"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
	"github.com/alvor-technologies/iag-contract-management/internal/realtime"
)

// With APPROVAL_CHAINS_FROM_DB on, the chain store's routes replace the stored
// matrix ones at the same URLs. gin panics at startup on a clashing route, so
// registering the whole API is the test. Requires TEST_DATABASE_URL.
func TestRoutesMountWithStoredApprovalChains(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if url == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pg, err := persistence.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	defer models.ResetGovernanceChains()

	gin.SetMode(gin.TestMode)
	routes := func(on bool) map[string]string {
		cfg := config.Config{ApprovalChainsFromDB: on}
		mvc := app.NewMVC(cfg, pg, nil)
		r := gin.New()
		registerRoutes(r.Group("/v1"), mvc, realtime.NewHub(mvc.Model))
		out := map[string]string{}
		for _, rt := range r.Routes() {
			out[rt.Method+" "+rt.Path] = rt.Handler
		}
		return out
	}

	off := routes(false)
	requestRoutes := []string{
		"GET /v1/governance/requests", "POST /v1/governance/requests", "GET /v1/governance/requests/meta",
		"GET /v1/governance/requests/:ref", "PATCH /v1/governance/requests/:ref", "GET /v1/governance/requests/:ref/history",
		"POST /v1/governance/requests/:ref/submit", "POST /v1/governance/requests/:ref/approve",
		"POST /v1/governance/requests/:ref/pay", "POST /v1/governance/requests/:ref/reject",
		"POST /v1/governance/requests/:ref/amend", "POST /v1/governance/requests/:ref/cancel",
		"POST /v1/governance/requests/:ref/issue", "POST /v1/governance/requests/:ref/return",
	}
	for _, k := range requestRoutes {
		if _, ok := off[k]; !ok {
			t.Errorf("switch off: %s not mounted (reads are always on, writes answer 409)", k)
		}
	}
	for _, k := range []string{
		"GET /v1/governance/approval-chains", "PUT /v1/governance/approval-chains/:chain",
		"POST /v1/governance/approval-chains/reload", "GET /v1/governance/approval-chains/:chain",
	} {
		if h, ok := off[k]; !ok || strings.Contains(h, "chainhttp") {
			t.Errorf("switch off: %s = %q, want the stored-matrix handler", k, h)
		}
	}
	for k := range off {
		if strings.Contains(k, "/admin/approval-chains") {
			t.Errorf("switch off: unexpected route %s", k)
		}
	}

	// NewMVC starts the chain store when the switch is on.
	on := routes(true)
	for _, k := range requestRoutes {
		if _, ok := on[k]; !ok {
			t.Errorf("chains from db: %s not mounted", k)
		}
	}
	for _, k := range []string{
		"GET /v1/governance/approval-chains", "GET /v1/governance/approval-chains/:chain",
		"GET /v1/governance/admin/approval-chains", "PUT /v1/governance/admin/approval-chains/:chain",
		"POST /v1/governance/admin/approval-chains/:chain/confirm", "DELETE /v1/governance/admin/approval-chains/:chain/draft",
		"GET /v1/governance/admin/approval-chains/:chain/history", "POST /v1/governance/admin/approval-chains/reload",
		"GET /v1/approval-chains", "GET /v1/approval-chains/:chain", "GET /v1/admin/approval-chains",
		"PUT /v1/admin/approval-chains/:chain", "POST /v1/admin/approval-chains/:chain/confirm",
		"GET /v1/admin/approval-chains/:chain/history",
	} {
		if _, ok := on[k]; !ok {
			t.Errorf("switch on: %s not mounted", k)
		}
	}
	for _, k := range []string{"GET /v1/governance/approval-chains", "GET /v1/governance/approval-chains/:chain"} {
		if !strings.Contains(on[k], "chainhttp") {
			t.Errorf("switch on: %s = %q, want the chain store handler", k, on[k])
		}
	}
	if _, ok := on["POST /v1/governance/approval-chains/reload"]; ok {
		t.Error("switch on: the stored-matrix reload route is still mounted")
	}
}

func TestValidateDraftRefusesWhatTheServiceCannotRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.PUT("/admin/approval-chains/:chain", validateDraft, func(c *gin.Context) { c.Status(http.StatusOK) })

	desk := func(key, perm string, extra string) string {
		return `{"key":"` + key + `","label":"` + key + `","rolePatterns":[".+"],"requiredPerm":"` + perm + `"` + extra + `}`
	}
	pay := func(desks ...string) string {
		return `{"label":"x","desks":[` + strings.Join(desks, ",") + `]}`
	}
	pm := desk("PM Approval", models.StagePermission(models.ChainGovPayment, "PM Approval"), "")
	auth := desk("Payment Authorization", models.StagePermission(models.ChainGovPayment, "Payment Authorization"), "")
	cases := []struct {
		name, chain, body string
		want              int
	}{
		{"valid, terminal label left out", "gov.payment", pay(pm, auth), 200},
		{"authorization desk dropped", "gov.payment", pay(pm), 400},
		{"unknown permission", "gov.payment", pay(desk("PM Approval", "made.up", ""), auth), 400},
		{"no permission", "gov.payment", pay(desk("PM Approval", "", ""), auth), 400},
		{"value band", "gov.payment", pay(desk("PM Approval", models.StagePermission(models.ChainGovPayment, "PM Approval"), `,"minValue":5000000`), auth), 400},
		{"skippable", "gov.payment", pay(desk("PM Approval", models.StagePermission(models.ChainGovPayment, "PM Approval"), `,"skippable":true`), auth), 400},
		{"terminal label fixed", "gov.payment", `{"terminalLabel":"Done","desks":[` + pm + `,` + auth + `]}`, 400},
		{"variation needs two desks", "gov.variation", `{"desks":[` + desk("Project Manager", models.StagePermission(models.ChainGovVariation, "Project Manager"), "") + `]}`, 400},
		{"unknown chain", "gov.nope", pay(pm), 400},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/admin/approval-chains/"+tc.chain, strings.NewReader(tc.body))
		r.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s: status %d (%s), want %d", tc.name, w.Code, strings.TrimSpace(w.Body.String()), tc.want)
		}
	}
}
