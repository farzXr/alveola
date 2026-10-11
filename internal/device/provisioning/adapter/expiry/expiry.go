// Package expiry — показатели сроков действия PKI устройств для
// оповещений AL-CA-EXPIRY и AL-CERT-EXPIRY (R1.7.3; 07-slo-catalog.md,
// разделы 7 и 2.3; плейбуки 13-runbook.md, 4.29 и 4.30):
//
//   - alveola_device_ca_expiry_timestamp_seconds{ca} — окончание срока
//     каждого удостоверяющего центра набора доверия иерархии устройств
//     (provisioning.device_ca_file: корень и промежуточные центры step-ca).
//     Набор, которым точка входа проверяет сертификаты устройств, — тот же,
//     что у брокера: истёк промежуточный центр — отказывают все устройства
//     с его сертификатами;
//   - alveola_device_certificates_active и …_expiring — действующие
//     операционные сертификаты и те из них, что истекают меньше чем через
//     14 суток (доля — в правиле).
//
// Значения считаются при каждом сборе метрик: срок центров — из набора,
// прочитанного при запуске (файл меняется только выкатом), сертификаты —
// запросом к реестру, как сроки заявок у планировщика (R1.5.2).
package expiry

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// Метрики.
const (
	CAExpiryMetric = "alveola_device_ca_expiry_timestamp_seconds"
	ActiveMetric   = "alveola_device_certificates_active"
	ExpiringMetric = "alveola_device_certificates_expiring"
)

// Within — горизонт «истекает скоро» (07-slo-catalog.md, раздел 7: 14 суток;
// устройство продлевает сертификат за 14 суток до истечения, R1.1.6).
const Within = 14 * 24 * time.Hour

// CA — удостоверяющий центр набора доверия.
type CA struct {
	Name     string
	NotAfter time.Time
}

// ParseCAs — центры (сертификаты с признаком CA) набора PEM.
func ParseCAs(bundle []byte) ([]CA, error) {
	var out []CA
	for rest := bundle; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("expiry: сертификат набора доверия: %w", err)
		}
		if c.IsCA {
			out = append(out, CA{Name: c.Subject.CommonName, NotAfter: c.NotAfter})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("expiry: в наборе доверия нет удостоверяющих центров")
	}
	return out, nil
}

// Counter — счёт сертификатов (repo.Expiry).
type Counter interface {
	Count(ctx context.Context, tx pgx.Tx, now time.Time, within time.Duration) (active, expiring int64, err error)
}

// CountFunc — действующие сертификаты и истекающие из них на момент сбора.
type CountFunc func(ctx context.Context) (active, expiring int64, err error)

// Counting — счёт по реестру в транзакции роли выпуска.
func Counting(pool *pg.Pool, counter Counter, clk clock.Clock) CountFunc {
	return func(ctx context.Context) (active, expiring int64, err error) {
		// И-10 tenant-isolation.md: реестр сертификатов — роль выпуска.
		err = pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) (err error) {
			active, expiring, err = counter.Count(ctx, tx, clk.Now(), Within)
			return err
		})
		return active, expiring, err
	}
}

// Register регистрирует показатели. Отказ базы при сборе — без значений
// сертификатов (ряд пропадает на время отказа) и запись в журнал: сбор
// метрик не должен падать целиком.
func Register(mp metric.MeterProvider, cas []CA, count CountFunc, logger *slog.Logger) error {
	meter := mp.Meter("alveola/internal/device/provisioning")
	caExpiry, err := meter.Float64ObservableGauge(CAExpiryMetric, metric.WithUnit("s"),
		metric.WithDescription("Окончание срока удостоверяющего центра иерархии устройств, Unix-время"))
	if err != nil {
		return err
	}
	active, err := meter.Int64ObservableGauge(ActiveMetric,
		metric.WithDescription("Действующие операционные сертификаты устройств"))
	if err != nil {
		return err
	}
	expiring, err := meter.Int64ObservableGauge(ExpiringMetric,
		metric.WithDescription("Действующие операционные сертификаты, истекающие меньше чем через 14 суток"))
	if err != nil {
		return err
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		for _, ca := range cas {
			o.ObserveFloat64(caExpiry, float64(ca.NotAfter.Unix()), metric.WithAttributes(attribute.String("ca", ca.Name)))
		}
		a, e, err := count(ctx)
		if err != nil {
			logger.WarnContext(ctx, "сроки действия сертификатов устройств не прочитаны", "err", err)
			return nil
		}
		o.ObserveInt64(active, a)
		o.ObserveInt64(expiring, e)
		return nil
	}, caExpiry, active, expiring)
	return err
}
