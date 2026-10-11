// Package pki — выпуск операционных сертификатов устройств (10f/02,
// Certificate Issuer; R1.1.3): проверка запроса на сертификат, правила
// повторного выпуска (10f/01, rebootstrapRule), выпуск удостоверяющим
// центром (step-ca) и запись в реестр сертификатов devices.device_certificates;
// отзыв (10f/04, Revoker; R1.1.5), ротация (10f/03, Rotator; R1.1.6).
package pki

import (
	"context"
	"crypto/md5" // #nosec G501 -- CertificateMD5: идентификатор сертификата у брокера, не защита
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// CertificateAuthority — удостоверяющий центр (10f/02): реализация —
// клиент step-ca (adapter/stepca). Порт, а не прямой вызов: тесты правил
// выпуска не зависят от поднятого центра.
type CertificateAuthority interface {
	// Sign выпускает сертификат по запросу csr с общим именем subject и
	// сроком ttl.
	Sign(ctx context.Context, csr *x509.CertificateRequest, subject string, ttl time.Duration) (Signed, error)
	// Revoke вносит сертификат serial в список отзыва с причиной reason.
	Revoke(ctx context.Context, serial *big.Int, reason domain.RevocationReason) error
}

// Signed — выпущенный центром сертификат и промежуточные центры цепочки.
type Signed struct {
	Certificate *x509.Certificate
	Chain       []*x509.Certificate
}

// Отказы центра.
var (
	// ErrCARejected — центр отверг запрос (4xx): повтор не поможет.
	ErrCARejected = errors.New("pki: удостоверяющий центр отказал")
	// ErrCAUnavailable — центр не ответил либо ответил 5xx: повтор
	// возможен (503 с Retry-After).
	ErrCAUnavailable = errors.New("pki: удостоверяющий центр недоступен")
)

// caErr помечает ошибку центра: отказ остаётся отказом, остальное —
// недоступность.
func caErr(op string, err error) error {
	if errors.Is(err, ErrCARejected) {
		return fmt.Errorf("pki: %s: %w", op, err)
	}
	return fmt.Errorf("pki: %s: %w: %w", op, ErrCAUnavailable, err)
}

// Repository — реестр сертификатов (adapter/repo). Все методы — в
// транзакции под ролью alveola_provisioner (строка И-10 реестра
// служебных доступов).
type Repository interface {
	// LockDevice сериализует выпуск для устройства до конца транзакции:
	// два одновременных запроса одного устройства не выпустят два
	// сертификата.
	LockDevice(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error
	// Device — устройство в реестре; false — его нет.
	Device(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (domain.DeviceRecord, bool, error)
	// FactoryDenied — заводской сертификат с отпечатком в перечне
	// запрещённых: по нему выпущен сертификат, отозванный как COMPROMISED.
	FactoryDenied(ctx context.Context, tx pgx.Tx, fingerprint string) (bool, error)
	// Certificates — все сертификаты устройства, новые первыми.
	Certificates(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]domain.Certificate, error)
	// Insert записывает выпущенный сертификат.
	Insert(ctx context.Context, tx pgx.Tx, c domain.Certificate) error
	// Revoke отмечает сертификаты отозванными с причиной reason в момент at.
	Revoke(ctx context.Context, tx pgx.Tx, ids []uuid.UUID, reason domain.RevocationReason, at time.Time) error
	// RevokedSince — отозванные не раньше since и не истёкшие в момент now
	// (повтор отзывов после восстановления центра, R1.1.5).
	RevokedSince(ctx context.Context, tx pgx.Tx, since, now time.Time) ([]domain.Certificate, error)
	// MarkPending отмечает сертификат ожидающим замещения сертификатом
	// successor до deadline (R1.1.6).
	MarkPending(ctx context.Context, tx pgx.Tx, id, successor uuid.UUID, deadline time.Time) error
	// ByMD5 — сертификат по MD5 (DER); false — нет в реестре (R1.1.6).
	ByMD5(ctx context.Context, tx pgx.Tx, sum string) (domain.Certificate, bool, error)
	// Activate — ISSUED → ACTIVE и конец окна перекрытия замещаемых в
	// момент at (R1.1.6).
	Activate(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) error
	// DueSupersede — ожидающие замещения с окном, закончившимся к now.
	DueSupersede(ctx context.Context, tx pgx.Tx, now time.Time) ([]domain.Certificate, error)
	// Expire отмечает EXPIRED истёкшие к now действующие сертификаты.
	Expire(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error)
}

// IssueInput — запрос выпуска: запрос на сертификат и идентичность из
// проверенного заводского сертификата.
type IssueInput struct {
	CSR                []byte
	DeviceID           uuid.UUID
	SerialNumber       string
	FactoryFingerprint [32]byte
}

// Issuer — выпуск операционного сертификата.
type Issuer struct {
	pool   *pg.Pool
	repo   Repository
	ca     CertificateAuthority
	ttl    time.Duration
	clock  clock.Clock
	logger *slog.Logger
}

// NewIssuer — выпуск со сроком сертификата ttl (не больше
// domain.MaxCertificateTTL, FR-17c: ttl = min(запрошенный, 90 суток),
// 10f/02 lifetimeRule).
func NewIssuer(pool *pg.Pool, repo Repository, ca CertificateAuthority, ttl time.Duration, clk clock.Clock, logger *slog.Logger) *Issuer {
	if ttl <= 0 || ttl > domain.MaxCertificateTTL {
		ttl = domain.MaxCertificateTTL
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Issuer{pool: pool, repo: repo, ca: ca, ttl: ttl, clock: clk, logger: logger}
}

// Issue выпускает операционный сертификат либо возвращает уже
// выпущенный на тот же ключ (повтор после потери ответа).
//
// Порядок: запрос на сертификат проверяется до обращения к базе
// (domain.ParseCSR: подпись, ключ, CN = device_id); под блокировкой
// устройства — реестр, перечень запрещённых, прежние сертификаты и
// решение domain.Decide; при повторном выпуске непривязанного устройства
// прежние действующие сертификаты отзываются с причиной SUPERSEDED в
// центре и в реестре; затем центр выпускает новый, и он записывается.
//
// Обращения к центру — внутри транзакции: блокировка устройства держится
// до записи, и два одновременных запроса не получат два сертификата.
// Отказ записи после выпуска оставляет в центре сертификат, которого нет
// у устройства (оно не получило ответ) и нет в реестре; он истечёт сам.
func (i *Issuer) Issue(ctx context.Context, in IssueInput) (domain.Certificate, error) {
	csr, err := domain.ParseCSR(in.CSR, in.DeviceID)
	if err != nil {
		return domain.Certificate{}, err
	}
	keySum := sha256.Sum256(csr.RawSubjectPublicKeyInfo)
	keyHash := hex.EncodeToString(keySum[:])
	factory := hex.EncodeToString(in.FactoryFingerprint[:])

	var out domain.Certificate
	// И-10 tenant-isolation.md: выпуск без контекста организации —
	// устройство на этом этапе ещё может быть не привязано.
	err = i.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		if err := i.repo.LockDevice(ctx, tx, in.DeviceID); err != nil {
			return err
		}
		dev, ok, err := i.repo.Device(ctx, tx, in.DeviceID)
		if err != nil {
			return err
		}
		if !ok || dev.SerialNumber != in.SerialNumber {
			return domain.ErrDeviceUnknown
		}
		denied, err := i.repo.FactoryDenied(ctx, tx, factory)
		if err != nil {
			return err
		}
		previous, err := i.repo.Certificates(ctx, tx, in.DeviceID)
		if err != nil {
			return err
		}
		now := i.clock.Now().UTC()
		decision, existing, err := domain.Decide(dev, denied, previous, keyHash, now)
		if err != nil {
			return err
		}
		if decision == domain.DecisionReturnExisting {
			out = *existing
			return nil
		}
		if err := i.supersede(ctx, tx, previous, now); err != nil {
			return err
		}
		signed, err := i.ca.Sign(ctx, csr, in.DeviceID.String(), i.ttl)
		if err != nil {
			return caErr("выпуск", err)
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		out = domain.Certificate{
			ID:                 id,
			DeviceID:           in.DeviceID,
			SerialHex:          SerialHex(signed.Certificate.SerialNumber),
			FactoryFingerprint: factory,
			PublicKeyHash:      keyHash,
			PEM:                encodeChain(signed),
			State:              domain.StateIssued,
			IssuedAt:           signed.Certificate.NotBefore.UTC(),
			ExpiresAt:          signed.Certificate.NotAfter.UTC(),
			MD5:                CertificateMD5(signed.Certificate),
		}
		return i.repo.Insert(ctx, tx, out)
	})
	if err != nil {
		return domain.Certificate{}, err
	}
	return out, nil
}

// supersede отзывает действующие сертификаты устройства, которому
// выпускается новый (10f/01: «успешный bootstrap отзывает ВСЕ ранее
// выданные сертификаты в состояниях Issued и Active»). Сюда доходит только
// непривязанное устройство (привязанное получает ErrRebootstrapBound),
// поэтому разрыв сессии не нужен: публикации непривязанного устройства
// отклоняет брокер (hook R0.6.1). Уже отозванный в центре сертификат
// (отказ центра) — не ошибка.
func (i *Issuer) supersede(ctx context.Context, tx pgx.Tx, previous []domain.Certificate, now time.Time) error {
	var ids []uuid.UUID
	for _, c := range previous {
		if !c.Usable(now) {
			continue
		}
		serial, ok := new(big.Int).SetString(c.SerialHex, 16)
		if !ok {
			return fmt.Errorf("pki: серийный номер %q", c.SerialHex)
		}
		if err := i.ca.Revoke(ctx, serial, domain.ReasonSuperseded); err != nil {
			if !errors.Is(err, ErrCARejected) {
				return caErr("отзыв прежнего сертификата", err)
			}
			i.logger.WarnContext(ctx, "прежний сертификат уже отозван в центре", "serial", c.SerialHex, "err", err)
		}
		ids = append(ids, c.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	return i.repo.Revoke(ctx, tx, ids, domain.ReasonSuperseded, now)
}

// SerialHex — серийный номер в шестнадцатеричном виде без ведущих нулей
// в нижнем регистре: так его пишут реестр и журнал брокера.
func SerialHex(n *big.Int) string { return strings.ToLower(n.Text(16)) }

// CertificateMD5 — MD5 сертификата (DER) в шестнадцатеричном виде, нижний
// регистр: так брокер называет сертификат сессии в поле username
// (mqtt.peer_cert_as_username = md5, R1.1.6), и по нему авторизационный
// hook находит сертификат в реестре. MD5 здесь — не защита: сертификат уже
// проверен TLS-стеком брокера по цепочке, а подобрать сертификат с тем же
// MD5 может только тот, кто подписывает сертификаты центром.
func CertificateMD5(c *x509.Certificate) string {
	sum := md5.Sum(c.Raw) // #nosec G401 -- идентификатор, выбранный брокером, а не защита (см. выше)
	return hex.EncodeToString(sum[:])
}

func encodeChain(s Signed) string {
	var b strings.Builder
	for _, c := range append([]*x509.Certificate{s.Certificate}, s.Chain...) {
		b.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	return b.String()
}

// Certificates — сертификаты устройства, новые первыми (статус для
// консоли поддержки, GetCertificateStatus; FR-34a, R1.4.4), под ролью
// alveola_provisioner (И-10: реестр сертификатов читает только она).
func (i *Issuer) Certificates(ctx context.Context, deviceID uuid.UUID) ([]domain.Certificate, error) {
	var out []domain.Certificate
	// И-10 tenant-isolation.md: чтение реестра сертификатов устройства.
	err := i.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) (err error) {
		out, err = i.repo.Certificates(ctx, tx, deviceID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("pki: сертификаты устройства: %w", err)
	}
	return out, nil
}
