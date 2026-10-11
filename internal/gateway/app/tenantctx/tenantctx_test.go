package tenantctx

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
)

func TestBind(t *testing.T) {
	t.Parallel()
	tenant, user := uuid.New(), uuid.New()
	ctx := authn.WithPrincipal(t.Context(), authn.Principal{Realm: authn.RealmClient, TenantID: tenant, UserID: user})

	tc, err := Bind(ctx, tenant.String())
	require.NoError(t, err)
	assert.Equal(t, Context{TenantID: tenant, UserID: user}, tc)

	// Чужая, неразбираемая, пустая — неразличимо NotFound (FR-51).
	for _, org := range []string{uuid.NewString(), "не-uuid", ""} {
		_, err := Bind(ctx, org)
		assert.True(t, apperr.Is(err, apperr.NotFound), org)
	}
	// Субъект без организации (сотрудник платформы, новый пользователь).
	noTenant := authn.WithPrincipal(t.Context(), authn.Principal{Realm: authn.RealmPlatform, UserID: user})
	_, err = Bind(noTenant, uuid.Nil.String())
	assert.True(t, apperr.Is(err, apperr.NotFound), "uuid.Nil не совпадает ни с чем")

	_, err = Bind(t.Context(), tenant.String())
	assert.True(t, apperr.Is(err, apperr.Unauthenticated), "без субъекта")
}
