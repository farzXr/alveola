package onboarding

import (
	"context"

	identityport "alveola/internal/identity/port"
	"alveola/internal/platform/authn"
)

// Federation — допуск входа через корпоративного провайдера организации
// (session.Federation; FR-3, R1.8.3): решение принимает Identity &
// Access (CheckFederatedLogin) — модуль, владеющий настройками
// федерации; Gateway передаёт ему псевдоним и утверждения проверенного
// токена.
type Federation struct {
	identity identityport.Identity
}

// NewFederation возвращает допуск федерированного входа.
func NewFederation(identity identityport.Identity) *Federation {
	return &Federation{identity: identity}
}

// Admit — session.Federation.
func (f *Federation) Admit(ctx context.Context, alias string, p *authn.Principal) error {
	req := identityport.CheckFederatedLoginRequest{IdpAlias: alias}
	if p != nil {
		req.Completed, req.TenantID, req.Email = true, p.TenantID, p.Email
	}
	_, err := f.identity.CheckFederatedLogin(ctx, req)
	return err
}
