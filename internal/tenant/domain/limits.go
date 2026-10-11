package domain

import (
	"fmt"
	"slices"
	"time"
)

// Channel — канал доставки оповещений; значения — alveola.common.v1.Channel
// без префикса.
type Channel string

// Каналы доставки.
const (
	ChannelEmail Channel = "EMAIL"
	ChannelPush  Channel = "PUSH"
	ChannelSMS   Channel = "SMS"
)

// Limits — пределы тарифа. Состав совпадает с тарифной таблицей
// (14-pricing-model.md, раздел 2; 10e/07-quota-service.puml): предел,
// которого нет в таблице, взять неоткуда, а предел из таблицы, которого
// нет здесь, не применяется.
type Limits struct {
	// Devices — устройств в организации (FR-15).
	Devices int32
	// RulesPerDevice — пороговых правил на устройство по эффективному
	// набору (FR-24; считает Monitoring & Rules, решение Р-11).
	RulesPerDevice int32
	// Users — пользователей организации (FR-11a).
	Users int32
	// Sites — площадок в организации (BR-28).
	Sites int32
	// RetentionDays — срок хранения истории показаний (Р-7).
	RetentionDays int32
	// SiteRolesEnabled — доступны роли уровня площадки.
	SiteRolesEnabled bool
	// SMSQuotaPerMonth — квота SMS в месяц (решение Р-6); 0 — канала нет.
	SMSQuotaPerMonth int32
	// FallbackChannelEnabled — переключение на резервный канал (FR-27b).
	FallbackChannelEnabled bool
	// Channels — доступные каналы доставки.
	Channels []Channel
}

// Actor — кто выдал расширение лимитов (alveola.common.v1.Actor):
// тип субъекта и его идентификатор в пространстве этого типа.
type Actor struct {
	Type string
	ID   string
}

// LimitOverride — индивидуальное расширение лимитов (CustomLimitOverride,
// FR-45). Поле nil означает «не переопределено»: ноль — законный предел,
// и трактовка нуля как «не задано» молча возвращала бы тарифный предел
// там, где он должен быть нулевым (10e/07-quota-service.puml).
type LimitOverride struct {
	DeviceLimit          *int32
	RulesPerDeviceLimit  *int32
	UserLimit            *int32
	HistoryRetentionDays *int32
	SiteLimit            *int32
	ReasonCode           string
	GrantedBy            Actor
	// ExpiresAt — срок действия, обязателен: бессрочное расширение
	// означает, что тариф для организации перестал действовать.
	ExpiresAt time.Time
}

// EffectiveLimits — пределы, действующие для организации сейчас: тариф с
// учётом НЕИСТЁКШЕГО расширения (GetPlanLimitsResponse). Вызывающему
// отдаётся уже эффективное значение, а не тариф и расширение по
// отдельности, которое он мог бы применить с истёкшим сроком.
type EffectiveLimits struct {
	Plan Plan
	Limits
	// Overridden — действует индивидуальное расширение.
	Overridden bool
	// OverrideExpiresAt — срок действующего расширения; нулевой — нет.
	OverrideExpiresAt time.Time
}

// PlanCatalog — пределы каждого тарифа.
type PlanCatalog struct {
	base map[Plan]Limits
}

// NewPlanCatalog проверяет, что у каждого тарифа перечня есть пределы:
// отсутствие тарифа — отказ при запуске, а не нулевые пределы во время
// работы (10e/07-quota-service.puml, siteQuotaRule).
func NewPlanCatalog(base map[Plan]Limits) (PlanCatalog, error) {
	for _, p := range Plans {
		if _, ok := base[p]; !ok {
			return PlanCatalog{}, fmt.Errorf("tenant: у тарифа %s нет пределов", p)
		}
	}
	return PlanCatalog{base: base}, nil
}

// DefaultPlanCatalog — тарифная таблица 14-pricing-model.md, раздел 2.
//
// Решения реализации там, где таблица не даёт числа:
//   - сроки хранения в месяцах переведены в сутки: 3 месяца — 90, 12
//     месяцев — 365, «до 5 лет» — 1825;
//   - для Enterprise «по договору» базовым пределом взята нижняя граница
//     таблицы («от 100» устройств) либо предел Pro; фактический предел
//     договора задаётся индивидуальным расширением (FR-45), а не правкой
//     таблицы.
func DefaultPlanCatalog() PlanCatalog {
	emailPush := []Channel{ChannelEmail, ChannelPush}
	all := []Channel{ChannelEmail, ChannelSMS, ChannelPush}
	c, err := NewPlanCatalog(map[Plan]Limits{
		PlanTrial: {
			Devices: 5, RulesPerDevice: 3, Users: 3, Sites: 1, RetentionDays: 14,
			Channels: emailPush,
		},
		PlanBasic: {
			Devices: 10, RulesPerDevice: 3, Users: 5, Sites: 1, RetentionDays: 90,
			Channels: emailPush,
		},
		PlanPro: {
			Devices: 100, RulesPerDevice: 10, Users: 30, Sites: 20, RetentionDays: 365,
			SiteRolesEnabled: true, SMSQuotaPerMonth: 100, FallbackChannelEnabled: true,
			Channels: all,
		},
		PlanEnterprise: {
			Devices: 100, RulesPerDevice: 30, Users: 30, Sites: 20, RetentionDays: 1825,
			SiteRolesEnabled: true, SMSQuotaPerMonth: 100, FallbackChannelEnabled: true,
			Channels: all,
		},
	})
	if err != nil {
		panic(err) // таблица задана в коде: отсутствие тарифа — дефект сборки
	}
	return c
}

// For возвращает пределы тарифа p с учётом расширения o в момент now.
// Расширение действует до ExpiresAt (не включительно) и перекрывает
// тариф ПО ПОЛЯМ; расширение без срока не применяется.
func (c PlanCatalog) For(p Plan, o *LimitOverride, now time.Time) (EffectiveLimits, error) {
	base, ok := c.base[p]
	if !ok {
		return EffectiveLimits{}, fmt.Errorf("%w: %q", ErrUnknownPlan, p)
	}
	eff := EffectiveLimits{Plan: p, Limits: base}
	eff.Channels = slices.Clone(base.Channels)
	if o == nil || o.ExpiresAt.IsZero() || !now.Before(o.ExpiresAt) {
		return eff, nil
	}
	eff.Overridden = true
	eff.OverrideExpiresAt = o.ExpiresAt.UTC()
	apply := func(dst *int32, v *int32) {
		if v != nil {
			*dst = *v
		}
	}
	apply(&eff.Devices, o.DeviceLimit)
	apply(&eff.RulesPerDevice, o.RulesPerDeviceLimit)
	apply(&eff.Users, o.UserLimit)
	apply(&eff.RetentionDays, o.HistoryRetentionDays)
	apply(&eff.Sites, o.SiteLimit)
	return eff, nil
}
