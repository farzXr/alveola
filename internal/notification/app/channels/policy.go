package channels

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
)

// Выключатель push организации (EN-R2.7c, R2.7.3; 08-threat-model…,
// раздел 5.7, мера 3 и раздел 7, пункт 9). Push — необязательный канал с
// трансграничной передачей, и решение о ней — за организацией как
// оператором персональных данных: владелец включает push, приняв
// предупреждение об обязанностях оператора (port.OwnerPushNoticeText),
// и может выключить — тогда все подписки участников отзываются, а новые
// не принимаются. Пока владелец не решал, первая подписка в организации
// не принимается (предупреждение владельцу — до первой подписки);
// подписки, оформленные до появления выключателя, продолжают работать
// (domain.PushAllowed).

var errNoPolicies = errors.New("notification: настройка push организации не подключена")

// GetPushPolicy — port.Notifications.
func (m *Manager) GetPushPolicy(ctx context.Context, req port.GetPushPolicyRequest) (port.GetPushPolicyResponse, error) {
	var out port.PushPolicy
	err := m.d.Pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		var err error
		out, err = m.policy(ctx, tx)
		return err
	})
	if err != nil {
		return port.GetPushPolicyResponse{}, err
	}
	out.TenantID, out.OwnerNotice = req.TenantID, ownerNotice
	return port.GetPushPolicyResponse{Policy: out}, nil
}

// ownerNotice — действующий текст предупреждения владельцу: его версию
// проверяет SetPushPolicy, поэтому текст отдаёт модуль, а не Gateway.
var ownerNotice = port.PushNotice{Version: port.OwnerPushNoticeVersion, Text: port.OwnerPushNoticeText}

// GetPushConfig — port.Notifications (R2.5.2). Провайдеры — подключённые
// способы доставки канала push; разрешение владельца — настройка
// организации, как у GetPushPolicy.
func (m *Manager) GetPushConfig(ctx context.Context, req port.GetPushConfigRequest) (port.GetPushConfigResponse, error) {
	policy, err := m.GetPushPolicy(ctx, port.GetPushPolicyRequest(req))
	if err != nil {
		return port.GetPushConfigResponse{}, err
	}
	providers := make([]port.PushProvider, 0, len(m.d.Providers))
	for key := range m.d.Providers {
		if key.Channel == domain.ChannelPush {
			providers = append(providers, key.Push)
		}
	}
	return port.GetPushConfigResponse{Providers: providers, VAPIDPublicKey: m.d.VAPIDPublicKey,
		CrossBorderNotice:   port.PushNotice{Version: port.CrossBorderNoticeVersion, Text: port.CrossBorderNoticeText},
		OrganizationEnabled: policy.Policy.Enabled}, nil
}

// SetPushPolicy — port.Notifications. Под исключительной блокировкой
// настройки: выключение и добавление push-канала не перемежаются
// (insert). Выключение без изменения (уже выключено) повторно ничего не
// отзывает: каналов уже нет.
func (m *Manager) SetPushPolicy(ctx context.Context, req port.SetPushPolicyRequest) (port.SetPushPolicyResponse, error) {
	if m.d.Policies == nil {
		return port.SetPushPolicyResponse{}, apperr.Wrap(apperr.Unavailable, errNoPolicies)
	}
	if req.Enabled && req.OwnerNoticeVersion != port.OwnerPushNoticeVersion {
		return port.SetPushPolicyResponse{}, apperr.InvalidInput(apperr.Violation{Pointer: "/ownerNoticeVersion",
			Detail: "Чтобы включить push, примите предупреждение об обязанностях оператора (версия " +
				port.OwnerPushNoticeVersion + ").", Code: "consent-required"})
	}
	var (
		out     port.PushPolicy
		revoked int
	)
	err := m.d.Pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		if err := m.d.Policies.Lock(ctx, tx, req.TenantID, false); err != nil {
			return err
		}
		prev, found, err := m.d.Policies.Get(ctx, tx)
		if err != nil {
			return err
		}
		now := m.d.Clock.Now()
		p := domain.PushPolicy{TenantID: req.TenantID, Enabled: req.Enabled, OwnerNoticeVersion: prev.OwnerNoticeVersion,
			ChangedBy: req.UserID, ChangedAt: now}
		if req.Enabled {
			p.OwnerNoticeVersion = req.OwnerNoticeVersion
		}
		if found && prev.Enabled == p.Enabled && prev.OwnerNoticeVersion == p.OwnerNoticeVersion {
			p = prev // повтор: момент и автор прежние
		} else if err := m.d.Policies.Upsert(ctx, tx, p); err != nil {
			return err
		}
		if !req.Enabled {
			if revoked, err = m.d.Repo.RevokeAllOfKind(ctx, tx, domain.ChannelPush, now); err != nil {
				return err
			}
		}
		out = policyInfo(&p, false)
		return nil
	})
	if err != nil {
		return port.SetPushPolicyResponse{}, err
	}
	out.TenantID, out.OwnerNotice = req.TenantID, ownerNotice
	return port.SetPushPolicyResponse{Policy: out, RevokedChannels: int32(revoked)}, nil // #nosec G115 -- подписок организации — сотни
}

// policy — настройка организации транзакции tx в типах порта.
func (m *Manager) policy(ctx context.Context, tx pgx.Tx) (port.PushPolicy, error) {
	if m.d.Policies == nil {
		return port.PushPolicy{Enabled: true}, nil
	}
	p, found, err := m.d.Policies.Get(ctx, tx)
	if err != nil {
		return port.PushPolicy{}, err
	}
	if found {
		return policyInfo(&p, false), nil
	}
	hasPush, err := m.d.Repo.AnyVerified(ctx, tx, domain.ChannelPush)
	if err != nil {
		return port.PushPolicy{}, err
	}
	return policyInfo(nil, hasPush), nil
}

// pushAllowed — можно ли добавить push-канал в организации транзакции
// tx; отказ — apperr.Conflict с пояснением для участника.
func (m *Manager) pushAllowed(ctx context.Context, tx pgx.Tx) error {
	if m.d.Policies == nil {
		return nil
	}
	p, found, err := m.d.Policies.Get(ctx, tx)
	if err != nil {
		return err
	}
	var hasPush bool
	if !found {
		if hasPush, err = m.d.Repo.AnyVerified(ctx, tx, domain.ChannelPush); err != nil {
			return err
		}
	}
	var policy *domain.PushPolicy
	if found {
		policy = &p
	}
	switch err := domain.PushAllowed(policy, hasPush); {
	case errors.Is(err, domain.ErrPushNotEnabled):
		return apperr.Explained(apperr.Conflict, err,
			"Push-уведомления в организации ещё не включены: их включает владелец организации в настройках.")
	case errors.Is(err, domain.ErrPushDisabled):
		return apperr.Explained(apperr.Conflict, err,
			"Владелец организации выключил push-уведомления; оповещения приходят по электронной почте.")
	default:
		return err
	}
}

// policyInfo — настройка в типах порта: p — строка настройки (nil — её
// нет), hasPush — есть ли подтверждённые push-каналы (для строки нет).
func policyInfo(p *domain.PushPolicy, hasPush bool) port.PushPolicy {
	if p == nil {
		return port.PushPolicy{Enabled: domain.PushAllowed(nil, hasPush) == nil}
	}
	return port.PushPolicy{TenantID: p.TenantID, Enabled: p.Enabled, Decided: true,
		AcceptedNoticeVersion: p.OwnerNoticeVersion, ChangedBy: p.ChangedBy, ChangedAt: p.ChangedAt}
}
