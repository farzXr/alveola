package pki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	adminport "alveola/internal/admin/port"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
)

// BrokerControl — управление брокером при отзыве (10f/04, BrokerControl;
// реализация — adapter/emqx, HTTP API EMQX).
type BrokerControl interface {
	// Ban запрещает подключение клиента clientID до until.
	Ban(ctx context.Context, clientID string, until time.Time, reason string) error
	// Kick разрывает активную сессию; false — сессии не было (не ошибка).
	Kick(ctx context.Context, clientID string) (bool, error)
	// Online — у клиента есть активная сессия.
	Online(ctx context.Context, clientID string) (bool, error)
}

// CRLPublisher — точка публикации списка отзыва (10f/05; реализация —
// adapter/crl): получить у центра список с новым отзывом и сразу отдавать
// его брокеру.
type CRLPublisher interface {
	Refresh(ctx context.Context) error
}

// MinBanTTL — нижняя граница срока запрета идентификатора клиента. Запрет
// закрывает окно, пока брокер не получил новый список отзыва: период
// обновления кэша EMQX 5.8.9 — не меньше минуты (меньшие значения брокер
// поднимает до минуты, проверено), плюс период получения списка
// приложением (crl.DefaultInterval, 10 с), плюс предел запроса списка
// брокером (5 с) и запас.
const MinBanTTL = 90 * time.Second

// RevokeInput — что отозвать (10f/04, RevokeInput).
type RevokeInput struct {
	DeviceID uuid.UUID
	// SerialHex — один сертификат; пусто — все действующие сертификаты
	// устройства.
	SerialHex string
	Reason    domain.RevocationReason
	// TenantID — организация, запросившая отзыв (R1.6.2): устройство
	// обязано ей принадлежать, и отзыв с причиной, о которой объявляется
	// (RevocationReason.Announced), публикует device.certificate.revoked.
	// uuid.Nil — отзыв по смене привязки или ротации.
	TenantID uuid.UUID
	// RequestedBy — пользователь, запросивший отзыв; uuid.Nil — автоматика.
	RequestedBy uuid.UUID
}

// RevokeResult — итог отзыва (10f/04, RevokeResult;
// RevokeCertificateResponse контракта).
type RevokeResult struct {
	// RevokedSerials — сертификаты, отозванные этим вызовом (уже
	// отозванные прежде сюда не входят).
	RevokedSerials []string
	RevokedAt      time.Time
	// SessionTerminated — брокер разорвал активную сессию.
	SessionTerminated bool
	// ClientIDBanned — идентификатор клиента запрещён на брокере.
	ClientIDBanned bool
	// BanUntil — до какого момента действует запрет.
	BanUntil time.Time
	// EffectiveAt — с какого момента повторное подключение отклоняется:
	// с запретом — момент запрета; без него (SUPERSEDED) — момент, когда
	// список с отзывом гарантированно у брокера.
	EffectiveAt time.Time
}

// Revoker — отзыв операционных сертификатов (10f/04, Revocation Manager).
type Revoker struct {
	pool   *pg.Pool
	repo   Repository
	ca     CertificateAuthority
	crl    CRLPublisher
	broker BrokerControl
	banTTL time.Duration
	clock  clock.Clock
	logger *slog.Logger
	events msgbus.Publisher
}

// SetEvents подключает публикатор devices.outbox для события
// device.certificate.revoked (R1.6.2). Без него отзыв по запросу
// организации с объявляемой причиной отказывает: отозвать молча, не
// закрыв тревоги устройства, хуже, чем не отозвать.
func (r *Revoker) SetEvents(p msgbus.Publisher) { r.events = p }

// errNoEvents — публикатор событий не подключён (SetEvents).
var errNoEvents = errors.New("pki: публикатор события отзыва не подключён")

// NewRevoker — отзыв со сроком запрета идентификатора клиента banTTL (не
// меньше MinBanTTL).
func NewRevoker(pool *pg.Pool, repo Repository, ca CertificateAuthority, crl CRLPublisher, broker BrokerControl,
	banTTL time.Duration, clk clock.Clock, logger *slog.Logger) *Revoker {
	if banTTL < MinBanTTL {
		banTTL = MinBanTTL
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Revoker{pool: pool, repo: repo, ca: ca, crl: crl, broker: broker, banTTL: banTTL, clock: clk, logger: logger}
}

// Revoke отзывает сертификаты устройства — четыре действия в нормативном
// порядке (FR-17a; 10f/04, revocationSequence):
//
//  1. запись в список отзыва центра (ca.Revoke) и отметка REVOKED в
//     реестре — под блокировкой выпуска устройства: одновременный выпуск
//     или ротация не выпустят сертификат «мимо» отзыва;
//  2. публикация нового списка (crl.Refresh): точка публикации отдаёт его
//     брокеру со следующего запроса;
//  3. запрет идентификатора клиента (= device_id) на banTTL — больше
//     периода обновления кэша брокера: без запрета клиент
//     переподключается за секунды и проходит проверку по старому списку;
//  4. разрыв активной сессии: проверка списка выполняется только при
//     установлении соединения, открытая сессия иначе жила бы до
//     истечения срока сертификата (BR-27, TC-FR17a-01).
//
// Шаги 3 и 4 не выполняются для SUPERSEDED (supersededException).
//
// Повтор безопасен и обязателен при ошибке (вызывающий — потребитель
// шины — повторяет с отсрочкой): центр, уже отозвавший сертификат,
// отвечает отказом, и это не ошибка; в реестре уже отозванный не
// меняется; список, запрет и разрыв идемпотентны. Порядок «центр, потом
// реестр» выбран ради повтора: отметка в реестре раньше центра при отказе
// центра оставила бы сертификат действующим в центре и «отозванным» в
// реестре — и повтор не нашёл бы, что отзывать. Шаги 2–4 выполняются и
// тогда, когда отзывать уже нечего (повтор после отказа брокера).
func (r *Revoker) Revoke(ctx context.Context, in RevokeInput) (RevokeResult, error) {
	if !in.Reason.Valid() {
		return RevokeResult{}, fmt.Errorf("pki: причина отзыва %q", in.Reason)
	}
	announce := in.TenantID != uuid.Nil && in.Reason.Announced()
	if announce && r.events == nil {
		return RevokeResult{}, errNoEvents
	}
	now := r.clock.Now().UTC()
	res := RevokeResult{RevokedAt: now}
	body := func(tx pgx.Tx) error {
		if err := r.repo.LockDevice(ctx, tx, in.DeviceID); err != nil {
			return err
		}
		if in.TenantID != uuid.Nil {
			d, found, err := r.repo.Device(ctx, tx, in.DeviceID)
			if err != nil {
				return err
			}
			if !found || d.TenantID != in.TenantID {
				return domain.ErrDeviceNotInTenant
			}
		}
		certs, err := r.repo.Certificates(ctx, tx, in.DeviceID)
		if err != nil {
			return err
		}
		targets, err := domain.RevocationTargets(certs, in.SerialHex, now)
		if err != nil {
			return err
		}
		ids, serials, err := r.revokeInCA(ctx, targets, in.Reason)
		if err != nil {
			return err
		}
		res.RevokedSerials = serials
		if len(ids) == 0 {
			return nil
		}
		if err := r.repo.Revoke(ctx, tx, ids, in.Reason, now); err != nil {
			return err
		}
		if !announce {
			return nil
		}
		// Событие — в той же транзакции, что отметка отзыва, от имени
		// рабочей роли с контекстом организации (у роли выпуска прав на
		// исходящую таблицу нет, 00-conventions.md, раздел 10.3): отзыв без
		// события оставил бы тревоги устройства открытыми навсегда.
		if err := pg.LeaveSystemRole(ctx, tx); err != nil {
			return err
		}
		return r.publishRevoked(ctx, tx, in, serials, now)
	}
	var err error
	if in.TenantID != uuid.Nil {
		// И-10 tenant-isolation.md: отзыв по запросу организации — та же
		// роль выпуска, с контекстом организации для записи события.
		err = r.pool.InSystemTenantTx(ctx, pg.RoleProvisioner, in.TenantID, body)
	} else {
		// И-10 tenant-isolation.md: отзыв при смене привязки и ротации —
		// без контекста организации: устройство к этому моменту уже
		// отвязано.
		err = r.pool.InSystemTx(ctx, pg.RoleProvisioner, body)
	}
	if err != nil {
		return RevokeResult{}, err
	}
	if len(res.RevokedSerials) > 0 || in.Reason.TerminatesSession() {
		if err := r.crl.Refresh(ctx); err != nil {
			return RevokeResult{}, fmt.Errorf("pki: публикация списка отзыва: %w", err)
		}
	}
	if !in.Reason.TerminatesSession() {
		res.EffectiveAt = r.clock.Now().UTC().Add(r.banTTL)
		return res, nil
	}
	clientID := in.DeviceID.String()
	// Была ли сессия — до запрета: EMQX разрывает её уже при запрете, и
	// разрыв (шаг 4) тогда отвечает «сессии нет».
	online, err := r.broker.Online(ctx, clientID)
	if err != nil {
		return RevokeResult{}, fmt.Errorf("pki: сессия устройства: %w", err)
	}
	res.BanUntil = r.clock.Now().UTC().Add(r.banTTL)
	if err := r.broker.Ban(ctx, clientID, res.BanUntil, "certificate revoked: "+string(in.Reason)); err != nil {
		return RevokeResult{}, fmt.Errorf("pki: запрет идентификатора клиента: %w", err)
	}
	res.ClientIDBanned = true
	res.EffectiveAt = r.clock.Now().UTC()
	kicked, err := r.broker.Kick(ctx, clientID)
	if err != nil {
		return RevokeResult{}, fmt.Errorf("pki: разрыв сессии: %w", err)
	}
	res.SessionTerminated = online || kicked
	r.logger.InfoContext(ctx, "сертификаты устройства отозваны", "device_id", in.DeviceID, "reason", in.Reason,
		"serials", res.RevokedSerials, "session_terminated", res.SessionTerminated, "ban_until", res.BanUntil)
	return res, nil
}

// publishRevoked записывает device.certificate.revoked и запись журнала
// действий организации (activity.recorded) в devices.outbox транзакции tx.
func (r *Revoker) publishRevoked(ctx context.Context, tx pgx.Tx, in RevokeInput, serials []string, at time.Time) error {
	ev := port.DeviceCertificateRevoked{
		DeviceID: in.DeviceID, TenantID: in.TenantID, Reason: string(in.Reason), RevokedSerials: serials,
		RevokedAt: msgbus.At(at),
	}
	if in.RequestedBy != uuid.Nil {
		by := in.RequestedBy
		ev.RequestedByUserID = &by
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("pki: тело события отзыва: %w", err)
	}
	if err := r.events.Publish(ctx, tx, msgbus.Event{
		Topic: port.TopicDeviceCertificateRevoked, Type: port.EventTypeDeviceCertificateRevoked,
		TenantID: in.TenantID, Key: msgbus.PartitionKey(in.TenantID, in.DeviceID), Payload: payload, OccurredAt: at,
	}); err != nil {
		return err
	}
	// Журнал действий организации (FR-35a, R2.7.1): код основания —
	// причина отзыва. Площадки в записи нет: реестр сертификатов площадку
	// устройства не хранит.
	a := adminport.UserActivity(in.TenantID, in.RequestedBy, adminport.ActivityDeviceCertificateRevoked,
		adminport.TargetDevice, in.DeviceID.String(), uuid.Nil, at)
	a.ReasonCode = string(in.Reason)
	return adminport.PublishActivity(ctx, tx, r.events, a)
}

// revokeInCA вносит сертификаты в список отзыва центра. Отказ центра (уже
// отозван — повтор после сбоя) — не ошибка.
func (r *Revoker) revokeInCA(ctx context.Context, certs []domain.Certificate, reason domain.RevocationReason) ([]uuid.UUID, []string, error) {
	ids := make([]uuid.UUID, 0, len(certs))
	serials := make([]string, 0, len(certs))
	for _, c := range certs {
		if err := r.revokeSerial(ctx, c.SerialHex, reason); err != nil {
			return nil, nil, err
		}
		ids = append(ids, c.ID)
		serials = append(serials, c.SerialHex)
	}
	return ids, serials, nil
}

func (r *Revoker) revokeSerial(ctx context.Context, serialHex string, reason domain.RevocationReason) error {
	serial, ok := new(big.Int).SetString(serialHex, 16)
	if !ok {
		return fmt.Errorf("pki: серийный номер %q", serialHex)
	}
	if err := r.ca.Revoke(ctx, serial, reason); err != nil {
		if !errors.Is(err, ErrCARejected) {
			return caErr("отзыв", err)
		}
		r.logger.WarnContext(ctx, "сертификат уже отозван в центре", "serial", serialHex, "err", err)
	}
	return nil
}

// Replay повторяет в центре отзыв сертификатов, отозванных в реестре не
// раньше since и ещё не истёкших, и публикует новый список (13-runbook.md,
// плейбук 4.43, шаг 2): база центра, восстановленная из копии, не знает
// отзывов, сделанных после копии, и без повтора брокер принял бы эти
// сертификаты по новому списку. Возвращает число сертификатов.
func (r *Revoker) Replay(ctx context.Context, since time.Time) (int, error) {
	var certs []domain.Certificate
	// И-10: реестр сертификатов, без контекста организации.
	err := r.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		var err error
		certs, err = r.repo.RevokedSince(ctx, tx, since, r.clock.Now())
		return err
	})
	if err != nil {
		return 0, err
	}
	for _, c := range certs {
		if err := r.revokeSerial(ctx, c.SerialHex, c.RevocationReason); err != nil {
			return 0, err
		}
	}
	if err := r.crl.Refresh(ctx); err != nil {
		return 0, fmt.Errorf("pki: публикация списка отзыва: %w", err)
	}
	return len(certs), nil
}
