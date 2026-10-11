// Package onboarding — шаги Gateway при входе пользователя: сверка
// профиля в Identity & Access (just-in-time, C4 L4
// 10g/03-profile-provisioner.puml).
package onboarding

import (
	"context"
	"log/slog"

	identityport "alveola/internal/identity/port"
	"alveola/internal/platform/authn"
)

// Profiles — сверка профиля пользователя с утверждениями токена.
type Profiles struct {
	identity identityport.Identity
	logger   *slog.Logger
}

// NewProfiles возвращает сверку профилей.
func NewProfiles(identity identityport.Identity, logger *slog.Logger) *Profiles {
	return &Profiles{identity: identity, logger: logger}
}

// Sync — хук сессии (session.WithPrincipalHook): после входа и после
// смены организации или подтверждения адреса профиль пользователя
// организации создаётся либо обновляется (identity.proto, ResolveSubject:
// «Gateway вызывает этот сервис на каждый вход»). Отказ сверки вход не
// прерывает: профиль — проекция, следующий вход повторит её.
//
// Утверждения имени передаются одним полем: Principal несёт полное имя
// (name), а профиль составляет отображаемое имя из имени и фамилии.
func (p *Profiles) Sync(ctx context.Context, pr authn.Principal) {
	_, err := p.identity.ResolveSubject(ctx, identityport.ResolveSubjectRequest{
		IdpSubjectID: pr.Subject, Email: pr.Email, GivenName: pr.Name,
		TenantID: pr.TenantID, EmailVerified: pr.EmailVerified,
	})
	if err != nil {
		p.logger.WarnContext(ctx, "профиль пользователя не сверен", "err", err)
	}
}
