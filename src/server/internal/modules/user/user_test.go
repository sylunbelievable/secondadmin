package user

import (
	"net/http"
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
)

func TestImpersonationDeniedBeforePasswordValidation(t *testing.T) {
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{TenantID: 1, UserID: 2, IsImpersonation: true})
	err := (service{}).reset(ctx, reset{})
	if err == nil || apperr.From(err).HTTPStatus != http.StatusForbidden || apperr.From(err).Message != "代理会话禁止重置用户密码" {
		t.Fatal(err)
	}
}
