package httpin

import (
	"context"

	"github.com/google/uuid"

	"alveola/api"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
)

// Настройка push организации (EN-R2.7c, R2.7.3; 08-threat-model…,
// раздел 5.7, мера 3). Право — organization.manage_billing (только
// Owner): решение о трансграничной передаче персональных данных
// участников принимает организация как оператор, а ответственность за
// неё неделима, как за биллинг и данные организации (FR-60;
// x-required-permission контракта, как у getSsoConfig и listActivityLog).

// GetPushPolicy — GET /organizations/{orgId}/notifications/push-policy.
func (s *Server) GetPushPolicy(ctx context.Context, _ api.GetPushPolicyRequestObject) (api.GetPushPolicyResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermManageBilling)
	if err != nil {
		return nil, err
	}
	resp, err := s.notifications.GetPushPolicy(ctx, notificationport.GetPushPolicyRequest{TenantID: tc.TenantID})
	if err != nil {
		return nil, err
	}
	return api.GetPushPolicy200JSONResponse(pushPolicy(resp.Policy)), nil
}

// UpdatePushPolicy — PUT /organizations/{orgId}/notifications/push-policy:
// включение — с версией принятого предупреждения владельцу; выключение
// отзывает push-каналы участников.
func (s *Server) UpdatePushPolicy(ctx context.Context, req api.UpdatePushPolicyRequestObject) (api.UpdatePushPolicyResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermManageBilling)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	in := notificationport.SetPushPolicyRequest{TenantID: tc.TenantID, UserID: tc.UserID, Enabled: req.Body.Enabled}
	if req.Body.OwnerNoticeVersion != nil {
		in.OwnerNoticeVersion = *req.Body.OwnerNoticeVersion
	}
	resp, err := s.notifications.SetPushPolicy(ctx, in)
	if err != nil {
		return nil, err
	}
	return api.UpdatePushPolicy200JSONResponse(pushPolicy(resp.Policy)), nil
}

// pushPolicy — настройка в типах контракта с действующим текстом
// предупреждения владельцу.
func pushPolicy(p notificationport.PushPolicy) api.PushPolicy {
	out := api.PushPolicy{Enabled: p.Enabled, Decided: p.Decided}
	out.OwnerNotice.Version = notificationport.OwnerPushNoticeVersion
	out.OwnerNotice.Text = notificationport.OwnerPushNoticeText
	if p.AcceptedNoticeVersion != "" {
		v := p.AcceptedNoticeVersion
		out.AcceptedNoticeVersion = &v
	}
	if p.ChangedBy != uuid.Nil {
		id := p.ChangedBy
		out.ChangedBy = &id
	}
	if !p.ChangedAt.IsZero() {
		at := p.ChangedAt
		out.ChangedAt = &at
	}
	return out
}
