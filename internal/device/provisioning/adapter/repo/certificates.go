// Package repo — реестр операционных сертификатов
// devices.device_certificates (R1.1.3; ротация — R1.1.6) и список отзыва
// devices.device_crl (R1.1.5). Все запросы — в транзакции под
// ролью alveola_provisioner (строка И-10 реестра служебных доступов):
// ей доступны четыре колонки devices.devices и таблица сертификатов.
package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stephenafamo/bob/dialect/psql"
	"github.com/stephenafamo/bob/dialect/psql/sm"

	"alveola/internal/device/provisioning/adapter/repo/dberrors"
	"alveola/internal/device/provisioning/adapter/repo/models"
	"alveola/internal/device/provisioning/app/pki"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/pg"
)

// Certificates — реализация pki.Repository.
type Certificates struct{}

var _ pki.Repository = Certificates{}

// ErrDuplicateSerial — центр выпустил сертификат с серийным номером, уже
// записанным в реестр (не должно случаться: номера центра случайны).
var ErrDuplicateSerial = errors.New("devices.device_certificates: серийный номер уже в реестре")

// LockDevice — консультативная блокировка выпуска для устройства до конца
// транзакции. Блокировка строки devices.devices (FOR UPDATE) роли выпуска
// недоступна: ей выдано только чтение четырёх колонок.
func (Certificates) LockDevice(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('provisioning:' || $1::text, 0))`,
		deviceID); err != nil {
		return fmt.Errorf("devices: блокировка выпуска: %w", err)
	}
	return nil
}

// Device — устройство в реестре: строка И-10, четыре колонки. SQL-строкой:
// модели devices.devices принадлежат модулю device/identity, а колонок
// за пределами прав роли модель запросила бы все.
func (Certificates) Device(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (domain.DeviceRecord, bool, error) {
	var (
		d      domain.DeviceRecord
		tenant *uuid.UUID
	)
	err := tx.QueryRow(ctx, `
		SELECT device_id, serial_number, status, tenant_id FROM devices.devices WHERE device_id = $1`,
		deviceID).Scan(&d.ID, &d.SerialNumber, &d.Status, &tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.DeviceRecord{}, false, nil
	}
	if err != nil {
		return domain.DeviceRecord{}, false, fmt.Errorf("devices.devices: чтение устройства: %w", err)
	}
	d.Bound = tenant != nil
	if tenant != nil {
		d.TenantID = *tenant
	}
	return d, true, nil
}

// FactoryDenied — перечень запрещённых заводских сертификатов: отпечаток,
// по которому выпущен сертификат, отозванный с причиной COMPROMISED
// (10f/04, compromisedRule; индекс device_certificates_fingerprint_idx).
func (Certificates) FactoryDenied(ctx context.Context, tx pgx.Tx, fingerprint string) (bool, error) {
	ok, err := models.DeviceCertificates.Query(
		models.SelectWhere.DeviceCertificates.FingerprintSha256.EQ(fingerprint),
		models.SelectWhere.DeviceCertificates.RevocationReason.EQ(string(domain.ReasonCompromised)),
	).Exists(ctx, pg.Bob(tx))
	if err != nil {
		return false, fmt.Errorf("devices.device_certificates: перечень запрещённых: %w", err)
	}
	return ok, nil
}

// Certificates — сертификаты устройства, новые первыми.
func (Certificates) Certificates(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]domain.Certificate, error) {
	rows, err := models.DeviceCertificates.Query(
		models.SelectWhere.DeviceCertificates.DeviceID.EQ(deviceID),
		sm.OrderBy(psql.Quote("issued_at")).Desc(),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("devices.device_certificates: сертификаты устройства: %w", err)
	}
	return toDomain(rows), nil
}

// RevokedSince — сертификаты, отозванные в реестре не раньше since и ещё не
// истёкшие в момент now: их отзыв повторяется в центре после его
// восстановления из резервной копии (13-runbook.md, плейбук 4.43, шаг 2).
func (Certificates) RevokedSince(ctx context.Context, tx pgx.Tx, since, now time.Time) ([]domain.Certificate, error) {
	rows, err := models.DeviceCertificates.Query(
		models.SelectWhere.DeviceCertificates.Status.EQ(string(domain.StateRevoked)),
		sm.Where(psql.Quote("revoked_at").GTE(psql.Arg(since.UTC()))),
		sm.Where(psql.Quote("expires_at").GT(psql.Arg(now.UTC()))),
		sm.OrderBy(psql.Quote("revoked_at")),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("devices.device_certificates: отозванные с %s: %w", since.Format(time.RFC3339), err)
	}
	return toDomain(rows), nil
}

func toDomain(rows models.DeviceCertificateSlice) []domain.Certificate {
	out := make([]domain.Certificate, 0, len(rows))
	for _, r := range rows {
		out = append(out, domain.Certificate{
			ID:                 r.CertificateID,
			DeviceID:           r.DeviceID,
			SerialHex:          r.SerialHex,
			FactoryFingerprint: r.FingerprintSha256,
			PublicKeyHash:      r.PublicKeySha256,
			PEM:                r.CertificatePem,
			State:              domain.CertificateState(r.Status),
			RevocationReason:   domain.RevocationReason(r.RevocationReason.V),
			IssuedAt:           r.IssuedAt.UTC(),
			ExpiresAt:          r.ExpiresAt.UTC(),
			RevokedAt:          r.RevokedAt.V.UTC(),
			SupersededBy:       r.SupersededBy.V,
			SupersedeDeadline:  r.SupersedeDeadline.V.UTC(),
			MD5:                r.CertificateMD5.V,
		})
	}
	return out
}

// MarkPending отмечает сертификат id ожидающим замещения сертификатом
// successor до deadline (ротация, R1.1.6). Повторная ротация того же
// сертификата (прежняя замена отозвана) переписывает замену и срок.
func (Certificates) MarkPending(ctx context.Context, tx pgx.Tx, id, successor uuid.UUID, deadline time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE devices.device_certificates
		SET status = 'PENDING_SUPERSEDE', superseded_by = $2, supersede_deadline = $3
		WHERE certificate_id = $1 AND status IN ('ISSUED', 'ACTIVE', 'PENDING_SUPERSEDE')`,
		id, successor, deadline.UTC())
	if err != nil {
		return fmt.Errorf("devices.device_certificates: ожидание замещения: %w", err)
	}
	return nil
}

// ByMD5 — сертификат с MD5 sum (шестнадцатеричный, нижний регистр); false —
// такого в реестре нет.
func (Certificates) ByMD5(ctx context.Context, tx pgx.Tx, sum string) (domain.Certificate, bool, error) {
	rows, err := models.DeviceCertificates.Query(
		models.SelectWhere.DeviceCertificates.CertificateMD5.EQ(sum),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return domain.Certificate{}, false, fmt.Errorf("devices.device_certificates: поиск по MD5: %w", err)
	}
	if len(rows) == 0 {
		return domain.Certificate{}, false, nil
	}
	return toDomain(rows[:1])[0], true, nil
}

// Activate переводит выпущенный сертификат id в ACTIVE и переносит конец
// окна перекрытия сертификатов, которые он замещает, на момент at
// (подтверждение применения нового, R1.1.6).
func (Certificates) Activate(ctx context.Context, tx pgx.Tx, id uuid.UUID, at time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE devices.device_certificates SET status = 'ACTIVE'
		WHERE certificate_id = $1 AND status = 'ISSUED'`, id); err != nil {
		return fmt.Errorf("devices.device_certificates: подтверждение: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE devices.device_certificates SET supersede_deadline = $2
		WHERE superseded_by = $1 AND status = 'PENDING_SUPERSEDE' AND supersede_deadline > $2`, id, at.UTC()); err != nil {
		return fmt.Errorf("devices.device_certificates: конец окна перекрытия: %w", err)
	}
	return nil
}

// DueSupersede — сертификаты, ожидающие замещения, окно перекрытия
// которых закончилось к моменту now.
func (Certificates) DueSupersede(ctx context.Context, tx pgx.Tx, now time.Time) ([]domain.Certificate, error) {
	rows, err := models.DeviceCertificates.Query(
		models.SelectWhere.DeviceCertificates.Status.EQ(string(domain.StatePendingSupersede)),
		sm.Where(psql.Quote("supersede_deadline").LTE(psql.Arg(now.UTC()))),
		sm.OrderBy(psql.Quote("supersede_deadline")),
	).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("devices.device_certificates: окно перекрытия: %w", err)
	}
	return toDomain(rows), nil
}

// Expire отмечает EXPIRED действующие сертификаты, срок которых истёк к
// моменту now (10f/00: Issued/Active/PendingSupersede → Expired), и
// возвращает их число.
func (Certificates) Expire(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE devices.device_certificates SET status = 'EXPIRED'
		WHERE status IN ('ISSUED', 'ACTIVE', 'PENDING_SUPERSEDE') AND expires_at <= $1`, now.UTC())
	if err != nil {
		return 0, fmt.Errorf("devices.device_certificates: истёкшие: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Insert записывает выпущенный сертификат.
func (Certificates) Insert(ctx context.Context, tx pgx.Tx, c domain.Certificate) error {
	status, issued, expires := string(c.State), c.IssuedAt.UTC(), c.ExpiresAt.UTC()
	md5 := sql.Null[string]{V: c.MD5, Valid: c.MD5 != ""}
	_, err := models.DeviceCertificates.Insert(&models.DeviceCertificateSetter{
		CertificateID:     &c.ID,
		DeviceID:          &c.DeviceID,
		SerialHex:         &c.SerialHex,
		FingerprintSha256: &c.FactoryFingerprint,
		PublicKeySha256:   &c.PublicKeyHash,
		CertificatePem:    &c.PEM,
		Status:            &status,
		IssuedAt:          &issued,
		ExpiresAt:         &expires,
		CertificateMD5:    &md5,
	}).Exec(ctx, pg.Bob(tx))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && dberrors.DeviceCertificateErrors.ErrUniqueDeviceCertificatesSerialHexKey.Is(pgErr) {
		return ErrDuplicateSerial
	}
	if err != nil {
		return fmt.Errorf("devices.device_certificates: вставка: %w", err)
	}
	return nil
}

// Revoke отмечает сертификаты ids отозванными. Уже отозванные не
// меняются: причина и момент первого отзыва сохраняются.
func (Certificates) Revoke(ctx context.Context, tx pgx.Tx, ids []uuid.UUID, reason domain.RevocationReason, at time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE devices.device_certificates
		SET status = 'REVOKED', revocation_reason = $2, revoked_at = $3
		WHERE certificate_id = ANY ($1) AND status <> 'REVOKED'`,
		ids, string(reason), sql.Null[time.Time]{V: at.UTC(), Valid: true})
	if err != nil {
		return fmt.Errorf("devices.device_certificates: отзыв: %w", err)
	}
	return nil
}
