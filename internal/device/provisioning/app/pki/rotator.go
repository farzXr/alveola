package pki

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// RotateInput — запрос ротации (10f/03, RotateInput): идентичность и
// серийный номер действующего сертификата — из проверенного TLS-соединения
// точки входа, запрос на сертификат — от устройства.
type RotateInput struct {
	CSR              []byte
	DeviceID         uuid.UUID
	CurrentSerialHex string
}

// RotateResult — новый сертификат и прежний (в состоянии
// PENDING_SUPERSEDE) — для ответа RotateCertificateResponse.
type RotateResult struct {
	Certificate domain.Certificate
	Superseded  domain.Certificate
}

// Rotator — плановая ротация операционного сертификата (10f/03, Rotation
// Handler; FR-17c, US-304): выпуск нового сертификата на новый ключ по
// действующему, окно перекрытия, подтверждение применения нового и отзыв
// прежнего с причиной SUPERSEDED.
type Rotator struct {
	pool    *pg.Pool
	repo    Repository
	ca      CertificateAuthority
	crl     CRLPublisher
	revoker *Revoker
	ttl     time.Duration
	overlap time.Duration
	clock   clock.Clock
	logger  *slog.Logger
}

// NewRotator — ротация со сроком нового сертификата ttl (как у выпуска,
// FR-17c) и окном перекрытия overlap (0 — domain.DefaultRotationOverlap).
func NewRotator(pool *pg.Pool, repo Repository, ca CertificateAuthority, crl CRLPublisher, revoker *Revoker,
	ttl, overlap time.Duration, clk clock.Clock, logger *slog.Logger) *Rotator {
	if ttl <= 0 || ttl > domain.MaxCertificateTTL {
		ttl = domain.MaxCertificateTTL
	}
	if overlap <= 0 {
		overlap = domain.DefaultRotationOverlap
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Rotator{pool: pool, repo: repo, ca: ca, crl: crl, revoker: revoker, ttl: ttl, overlap: overlap,
		clock: clk, logger: logger}
}

// Rotate выпускает сертификат взамен действующего (10f/03, rotationFlow):
//
//  1. сертификат соединения действует и принадлежит устройству; если он
//     уже ожидает замещения и замена выпущена на тот же ключ — вернуть её
//     (повтор после потери ответа, TC-FR17c-01);
//  2. новый сертификат на НОВЫЙ ключ (domain.DecideRotation);
//  3. прежний — PENDING_SUPERSEDE со ссылкой на замену и концом окна
//     перекрытия: он продолжает действовать, сессия не рвётся
//     (TC-FR17c-02), событие смены привязки не публикуется;
//  4. новый — устройству.
//
// Шаг 5 (отзыв прежнего с причиной SUPERSEDED) — не здесь: его выполняет
// задание по концу окна или по подтверждению нового (SupersedeDue,
// Confirm). Отзыв на шаге 3 оставил бы без связи устройство, не
// получившее ответа.
func (r *Rotator) Rotate(ctx context.Context, in RotateInput) (RotateResult, error) {
	csr, err := domain.ParseCSR(in.CSR, in.DeviceID)
	if err != nil {
		return RotateResult{}, err
	}
	keySum := sha256.Sum256(csr.RawSubjectPublicKeyInfo)
	keyHash := hex.EncodeToString(keySum[:])

	var (
		res     RotateResult
		revoked bool
	)
	// И-10 tenant-isolation.md: ротация, как выпуск, — без контекста
	// организации.
	err = r.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		if err := r.repo.LockDevice(ctx, tx, in.DeviceID); err != nil {
			return err
		}
		dev, ok, err := r.repo.Device(ctx, tx, in.DeviceID)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrCurrentInvalid
		}
		certs, err := r.repo.Certificates(ctx, tx, in.DeviceID)
		if err != nil {
			return err
		}
		now := r.clock.Now().UTC()
		plan, err := domain.DecideRotation(dev, certs, in.CurrentSerialHex, keyHash, now)
		if err != nil {
			return err
		}
		res.Superseded = plan.Current
		if plan.Existing != nil {
			res.Certificate = *plan.Existing
			return nil
		}
		if err := r.revokeReplaced(ctx, tx, plan.Revoke, now); err != nil {
			return err
		}
		revoked = len(plan.Revoke) > 0
		signed, err := r.ca.Sign(ctx, csr, in.DeviceID.String(), r.ttl)
		if err != nil {
			return caErr("выпуск при ротации", err)
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		res.Certificate = domain.Certificate{
			ID:                 id,
			DeviceID:           in.DeviceID,
			SerialHex:          SerialHex(signed.Certificate.SerialNumber),
			FactoryFingerprint: plan.Current.FactoryFingerprint,
			PublicKeyHash:      keyHash,
			PEM:                encodeChain(signed),
			State:              domain.StateIssued,
			IssuedAt:           signed.Certificate.NotBefore.UTC(),
			ExpiresAt:          signed.Certificate.NotAfter.UTC(),
			MD5:                CertificateMD5(signed.Certificate),
		}
		if err := r.repo.Insert(ctx, tx, res.Certificate); err != nil {
			return err
		}
		deadline := now.Add(r.overlap)
		if deadline.After(plan.Current.ExpiresAt) {
			// Окно не длиннее жизни прежнего: после истечения он и так
			// не действует.
			deadline = plan.Current.ExpiresAt
		}
		res.Superseded.State = domain.StatePendingSupersede
		res.Superseded.SupersededBy = id
		res.Superseded.SupersedeDeadline = deadline
		return r.repo.MarkPending(ctx, tx, plan.Current.ID, id, deadline)
	})
	if err != nil {
		return RotateResult{}, err
	}
	if revoked {
		// Отозванная замена — в списке для брокера; сам выпуск уже
		// состоялся, поэтому отказ публикации — запись в журнал: список
		// обновит цикл точки публикации (10 с).
		if err := r.crl.Refresh(ctx); err != nil {
			r.logger.WarnContext(ctx, "ротация: список отзыва не обновлён", "device_id", in.DeviceID, "err", err)
		}
	}
	r.logger.InfoContext(ctx, "сертификат устройства ротирован", "device_id", in.DeviceID,
		"serial", res.Certificate.SerialHex, "superseded", res.Superseded.SerialHex,
		"supersede_deadline", res.Superseded.SupersedeDeadline)
	return res, nil
}

// revokeReplaced отзывает прежнюю замену, выпущенную на другой ключ
// (10f/03, idempotencyRule: повторная ротация с другим ключом), — в
// центре, затем в реестре; без запрета идентификатора и разрыва сессии
// (SUPERSEDED).
func (r *Rotator) revokeReplaced(ctx context.Context, tx pgx.Tx, certs []domain.Certificate, now time.Time) error {
	if len(certs) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(certs))
	for _, c := range certs {
		serial, ok := new(big.Int).SetString(c.SerialHex, 16)
		if !ok {
			return fmt.Errorf("pki: серийный номер %q", c.SerialHex)
		}
		if err := r.ca.Revoke(ctx, serial, domain.ReasonSuperseded); err != nil {
			if !errors.Is(err, ErrCARejected) {
				return caErr("отзыв прежней замены", err)
			}
			r.logger.WarnContext(ctx, "прежняя замена уже отозвана в центре", "serial", c.SerialHex, "err", err)
		}
		ids = append(ids, c.ID)
	}
	return r.repo.Revoke(ctx, tx, ids, domain.ReasonSuperseded, now)
}

// Confirm — подтверждение сертификата сессией брокера: устройство deviceID
// опубликовало сообщение с сертификатом, MD5 которого sum (авторизационный
// hook). Выпущенный сертификат становится ACTIVE (10f/00: Issued →
// Active), а окно перекрытия прежнего, который он замещает, заканчивается
// сейчас — его отзовёт ближайший запуск задания (10f/03, досрочное
// завершение). Возвращает сертификат после подтверждения; false —
// сертификата нет в реестре (выпущен до R1.1.6 либо чужой центр).
func (r *Rotator) Confirm(ctx context.Context, deviceID uuid.UUID, sum string) (domain.Certificate, bool, error) {
	var (
		c     domain.Certificate
		found bool
	)
	// И-10: реестр сертификатов, без контекста организации.
	err := r.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		var err error
		c, found, err = r.repo.ByMD5(ctx, tx, sum)
		if err != nil || !found || c.DeviceID != deviceID {
			return err
		}
		now := r.clock.Now().UTC()
		if !c.Activates(now) {
			return nil
		}
		if err := r.repo.Activate(ctx, tx, c.ID, now); err != nil {
			return err
		}
		c.State = domain.StateActive
		return nil
	})
	if err != nil {
		return domain.Certificate{}, false, err
	}
	return c, found, nil
}

// SupersedeDue — шаг 5 ротации (10f/03, step5OwnerRule): сертификаты,
// ожидающие замещения, окно перекрытия которых закончилось (по сроку или
// по подтверждению нового), отзываются с причиной SUPERSEDED — в центре,
// в реестре и в списке отзыва, без запрета идентификатора и разрыва сессии
// (Revoker, supersededException); истёкшие действующие сертификаты
// отмечаются EXPIRED. Выполняется периодическим заданием (adapter/jobs).
// Возвращает число отозванных и отмеченных истёкшими.
func (r *Rotator) SupersedeDue(ctx context.Context) (revoked int, expired int64, err error) {
	var due []domain.Certificate
	// И-10: реестр сертификатов всех устройств, без контекста организации.
	err = r.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		var err error
		due, err = r.repo.DueSupersede(ctx, tx, r.clock.Now())
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	for _, c := range due {
		res, err := r.revoker.Revoke(ctx, RevokeInput{DeviceID: c.DeviceID, SerialHex: c.SerialHex, Reason: domain.ReasonSuperseded})
		if err != nil {
			return revoked, 0, err
		}
		revoked += len(res.RevokedSerials)
	}
	err = r.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		var err error
		expired, err = r.repo.Expire(ctx, tx, r.clock.Now())
		return err
	})
	if err != nil {
		return revoked, 0, err
	}
	if revoked > 0 || expired > 0 {
		r.logger.InfoContext(ctx, "окно перекрытия ротации: прежние сертификаты отозваны", "revoked", revoked, "expired", expired)
	}
	return revoked, expired, nil
}
