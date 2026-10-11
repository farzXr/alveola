package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Expiry — сроки действия операционных сертификатов для оповещения
// AL-CERT-EXPIRY (R1.7.3; 07-slo-catalog.md, раздел 7: доля устройств с
// сертификатом, истекающим менее чем через 14 суток, — не больше 1 %).
// Запрос — в транзакции под ролью alveola_provisioner (строка И-10: роль
// читает реестр сертификатов целиком). SQL-строкой: один агрегат.
type Expiry struct{}

// Count — действующие сертификаты (ACTIVE: именно им устройство
// подключается; прежний на время перекрытия ротации, PENDING_SUPERSEDE,
// уже заменён новым) и те из них, что истекают раньше now + within.
func (Expiry) Count(ctx context.Context, tx pgx.Tx, now time.Time, within time.Duration) (active, expiring int64, err error) {
	err = tx.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE expires_at < $1)
		FROM devices.device_certificates
		WHERE status = 'ACTIVE'`, now.Add(within).UTC()).Scan(&active, &expiring)
	if err != nil {
		return 0, 0, fmt.Errorf("devices.device_certificates: сроки действия: %w", err)
	}
	return active, expiring, nil
}
