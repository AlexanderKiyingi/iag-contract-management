package middleware

import (
	"context"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/platformauth"
)

// Governance approval desks match role patterns against the token's groups, so
// the session must carry them, and the approver built from it must be the
// token's identity.
func TestSessionFromClaimsCarriesGroupsIntoTheApprover(t *testing.T) {
	claims := &platformauth.Claims{
		Email: "alice@iag.test", Name: "Alice", Groups: []string{"finance", "staff"},
		Permissions: []string{"contracts.approve_payment_finance_review"},
	}
	claims.Subject = "u-1"
	sess := SessionFromClaims(context.Background(), claims, nil)
	if len(sess.Groups) != 2 || sess.Groups[0] != "finance" {
		t.Fatalf("groups = %v", sess.Groups)
	}
	a := models.GovActorFromSession(sess)
	if a.ID != "alice@iag.test" || a.UserID != "u-1" || a.StoredName() != "Alice" || a.Admin {
		t.Fatalf("approver = %+v", a)
	}
	// Groups plus the coarse role ("staff" maps to manager).
	if len(a.Roles) != 3 || a.Roles[2] != "manager" {
		t.Fatalf("roles = %v", a.Roles)
	}
	if !a.HasPerm("contracts.approve_payment_finance_review") || a.HasPerm("contracts.approve_payment_paid") {
		t.Fatal("HasPerm should follow the token's permissions")
	}
}
