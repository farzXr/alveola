package liveness

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"alveola/internal/device/runtime/domain"
	"alveola/internal/platform/clock"
)

// Tracker — входящие сигналы состояния связи (10h/02, Liveness Tracker):
// признак живости и смена привязки устройства.
type Tracker struct {
	store    Store
	producer Producer
	clock    clock.Clock
	logger   *slog.Logger
	commands Commands
}

// Commands — доставка команд устройству, вернувшемуся на связь
// (app/commands, R1.2.3; 10h/08, OnDeviceOnline).
type Commands interface {
	// OnDeviceSeen — признак живости: доставить отмеченные недоставленные.
	OnDeviceSeen(ctx context.Context, id uuid.UUID) error
	// OnDeviceOnline — переход в ONLINE: доставить ждущие и повторить
	// переданные без подтверждения.
	OnDeviceOnline(ctx context.Context, tenantID, id uuid.UUID) error
}

// SetCommands подключает доставку команд (до запуска подписчиков).
func (tr *Tracker) SetCommands(c Commands) { tr.commands = c }

// deliver — доставка команд после признака; отказ не мешает учёту
// признака: команда остаётся в базе и уйдёт со следующим.
func (tr *Tracker) deliver(ctx context.Context, id uuid.UUID, t domain.Transition, changed bool) {
	if tr.commands == nil {
		return
	}
	var err error
	if changed {
		err = tr.commands.OnDeviceOnline(ctx, t.Ref.TenantID, id)
	} else {
		err = tr.commands.OnDeviceSeen(ctx, id)
	}
	if err != nil {
		tr.logger.WarnContext(ctx, "runtime: доставка команд по признаку живости", "device_id", id, "err", err)
	}
}

// NewTracker возвращает обработчик сигналов.
func NewTracker(store Store, producer Producer, clk clock.Clock, logger *slog.Logger) *Tracker {
	if logger == nil {
		logger = slog.Default()
	}
	return &Tracker{store: store, producer: producer, clock: clk, logger: logger}
}

// OnHeartbeat — признак живости устройства id, принятый в момент
// receivedAt (опорное время — приём, а не часы устройства: 06, раздел
// 3.3a, received_at). Устройство без записи (не привязано) не
// отслеживается: непривязанное устройство не может «потерять связь» с
// организацией, которой у него нет (10h/02). Переход в ONLINE —
// событие с причиной RECONNECT: оно закрывает открытую тревогу о потере
// связи (reconnectRule).
func (tr *Tracker) OnHeartbeat(ctx context.Context, id uuid.UUID, receivedAt time.Time) error {
	t, changed, tracked, err := tr.store.Heartbeat(ctx, id, receivedAt, domain.HeartbeatTimeout)
	if err != nil {
		return fmt.Errorf("runtime: признак живости: %w", err)
	}
	if !tracked {
		return nil
	}
	if !changed {
		tr.deliver(ctx, id, t, false)
		return nil
	}
	if err := tr.producer.Publish(ctx, t); err != nil {
		// Состояние уже ONLINE, а событие не записано: вернуть прежнее —
		// повтор признака (через 30 с) повторит и переход.
		if rqErr := tr.store.Requeue(ctx, t); rqErr != nil {
			tr.logger.ErrorContext(ctx, "runtime: возврат состояния после отказа публикации", "device_id", id, "err", rqErr)
		}
		return fmt.Errorf("runtime: событие смены состояния: %w", err)
	}
	tr.deliver(ctx, id, t, true)
	return nil
}

// OnPresence — событие присутствия устройства id в брокере в момент at
// (вебхук EMQX, R1.2.5; 10h/01, cleanVsAbnormal):
//
//   - подключение — как признак живости: ONLINE немедленно (RECONNECT,
//     если был не на связи) и доставка команд;
//   - штатное отключение — OFFLINE с причиной CLEAN_DISCONNECT без
//     тревоги и срок возврата MaintenanceWindow: не вернувшееся
//     устройство обход переведёт в NOT_RETURNED_AFTER_MAINTENANCE, и
//     тревога будет (10h/04, cleanDisconnectRule);
//   - обрыв — ничего: потерю связи определяет порог признака живости
//     (устройство на нестабильном Wi-Fi переподключается за секунды,
//     немедленный OFFLINE давал бы тревогу на каждый микросбой — 10h/01,
//     abnormalDelayRule).
func (tr *Tracker) OnPresence(ctx context.Context, id uuid.UUID, kind domain.PresenceKind, at time.Time) error {
	switch kind {
	case domain.PresenceConnected:
		return tr.OnHeartbeat(ctx, id, at)
	case domain.PresenceDisconnectedClean:
		t, changed, tracked, err := tr.store.CleanDisconnect(ctx, id, at, domain.MaintenanceWindow)
		if err != nil {
			return fmt.Errorf("runtime: штатное отключение: %w", err)
		}
		if !tracked || !changed {
			return nil
		}
		if err := tr.producer.Publish(ctx, t); err != nil {
			if rqErr := tr.store.Requeue(ctx, t); rqErr != nil {
				tr.logger.ErrorContext(ctx, "runtime: возврат состояния после отказа публикации", "device_id", id, "err", rqErr)
			}
			return fmt.Errorf("runtime: событие штатного отключения: %w", err)
		}
		return nil
	case domain.PresenceDisconnectedAbnormal:
	}
	return nil
}

// BindingChange — смена привязки устройства (device.binding.changed).
type BindingChange struct {
	DeviceID uuid.UUID
	// TenantID, SiteID — текущие организация и площадка; TenantID = uuid.Nil —
	// устройство отвязано.
	TenantID uuid.UUID
	SiteID   uuid.UUID
	// PreviousTenantID — прежняя организация (у отвязки и принудительной
	// перепривязки, R1.4.5).
	PreviousTenantID uuid.UUID
	PreviousSiteID   uuid.UUID
	ChangedAt        time.Time
}

// OnBindingChanged — смена привязки снимает устройство с наблюдения либо
// ставит на него (10h/02, bindingChangeRule). Привязка и смена площадки —
// запись с организацией и площадкой (смена организации сбрасывает
// состояние). Отвязка — запись удаляется, и прежней организации
// публикуется OFFLINE с причиной DEVICE_UNBOUND: иначе обход через 85 с
// прислал бы ей тревогу о чужом устройстве, а открытая тревога о потере
// связи не закрылась бы никогда (устройство к ней не вернётся).
//
// Принудительная перепривязка в другую организацию (FORCE_REBOUND,
// R1.4.5) для прежней — та же отвязка: OFFLINE с причиной DEVICE_UNBOUND
// закрывает её тревоги по устройству (о потере связи и по правилам) — и
// только затем устройство ставится на наблюдение в новой организации с
// чистым состоянием.
func (tr *Tracker) OnBindingChanged(ctx context.Context, c BindingChange) error {
	rebound := c.TenantID != uuid.Nil && c.PreviousTenantID != uuid.Nil && c.PreviousTenantID != c.TenantID
	if c.TenantID != uuid.Nil && !rebound {
		if err := tr.store.Track(ctx, domain.DeviceRef{DeviceID: c.DeviceID, TenantID: c.TenantID, SiteID: c.SiteID}); err != nil {
			return fmt.Errorf("runtime: привязка устройства: %w", err)
		}
		return nil
	}
	if rebound {
		if err := tr.releasePrevious(ctx, c); err != nil {
			return err
		}
		if err := tr.store.Track(ctx, domain.DeviceRef{DeviceID: c.DeviceID, TenantID: c.TenantID, SiteID: c.SiteID}); err != nil {
			return fmt.Errorf("runtime: перепривязка устройства: %w", err)
		}
		return nil
	}
	return tr.releasePrevious(ctx, c)
}

// releasePrevious снимает устройство с наблюдения и публикует прежней
// организации OFFLINE с причиной DEVICE_UNBOUND.
func (tr *Tracker) releasePrevious(ctx context.Context, c BindingChange) error {
	prev, found, err := tr.store.Remove(ctx, c.DeviceID)
	if err != nil {
		return fmt.Errorf("runtime: отвязка устройства: %w", err)
	}
	if c.PreviousTenantID == uuid.Nil {
		return nil
	}
	t := domain.Transition{
		Ref:        domain.DeviceRef{DeviceID: c.DeviceID, TenantID: c.PreviousTenantID, SiteID: c.PreviousSiteID},
		From:       domain.StatusUnknown,
		To:         domain.StatusOffline,
		Reason:     domain.ReasonDeviceUnbound,
		LastSeenAt: c.ChangedAt,
		ChangedAt:  c.ChangedAt,
	}
	if found {
		t.From = prev.Status
		if !prev.LastSeenAt.IsZero() {
			t.LastSeenAt = prev.LastSeenAt
		}
	}
	// Публикуется и без записи (хранилище могло быть утрачено): закрыть
	// тревоги прежней организации нужно в любом случае, а повтор события
	// владелец тревог обрабатывает идемпотентно.
	if err := tr.producer.Publish(ctx, t); err != nil {
		return fmt.Errorf("runtime: событие отвязки: %w", err)
	}
	return nil
}

// OnCertificateRevoked — организация tenantID отозвала сертификат
// устройства id, не отвязывая его, в момент at (device.certificate.revoked,
// R1.6.2; 10h/06, reasonMatters): устройство переводится в OFFLINE с
// причиной CERTIFICATE_REVOKED и снимается с обхода — иначе через порог
// обход прислал бы тревогу о потере связи об устройстве, которое не
// подключится по определению, — и организации публикуется переход:
// Monitoring & Rules закрывает открытые тревоги устройства (FR-22e). Запись
// не удаляется: устройство по-прежнему привязано, и после нового выпуска
// сертификата признак живости вернёт его в ONLINE. Записи нет (хранилище
// утрачено) — событие всё равно публикуется: закрыть тревоги нужно в
// любом случае. Запись другой организации (устройство с тех пор
// перепривязано) — ничего: тревоги прежней закрыла смена привязки. Отказ
// публикации возвращается шине — повтор доставки повторит и переход.
func (tr *Tracker) OnCertificateRevoked(ctx context.Context, id, tenantID uuid.UUID, at time.Time) error {
	t, publish, err := tr.store.CertificateRevoked(ctx, domain.DeviceRef{DeviceID: id, TenantID: tenantID}, at)
	if err != nil {
		return fmt.Errorf("runtime: отзыв сертификата устройства: %w", err)
	}
	if !publish {
		return nil
	}
	if err := tr.producer.Publish(ctx, t); err != nil {
		return fmt.Errorf("runtime: событие отзыва сертификата: %w", err)
	}
	return nil
}
