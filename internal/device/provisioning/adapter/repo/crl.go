package repo

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"

	"alveola/internal/device/provisioning/domain"
)

// CRLs — точка публикации списка отзыва devices.device_crl (R1.1.5;
// 10f/05, ArtifactStore). Запросы — в транзакции под ролью
// alveola_provisioner (строка И-10). SQL-строкой: таблица из одной строки,
// модель bob ей не нужна.
type CRLs struct{}

// ErrNoCRL — список ещё не получен ни одной репликой.
var ErrNoCRL = errors.New("devices.device_crl: список отзыва ещё не получен")

// Put сохраняет список, если его номер не меньше сохранённого: реплика с
// устаревшим ответом центра не откатывает список назад, а повторное
// получение того же списка обновляет момент получения (возраст
// публикации).
func (CRLs) Put(ctx context.Context, tx pgx.Tx, c domain.CRL) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO devices.device_crl (id, crl_der, crl_number, this_update, next_update, fetched_at)
		VALUES (1, $1, $2::numeric, $3, $4, $5)
		ON CONFLICT (id) DO UPDATE
		SET crl_der = EXCLUDED.crl_der, crl_number = EXCLUDED.crl_number, this_update = EXCLUDED.this_update,
		    next_update = EXCLUDED.next_update, fetched_at = EXCLUDED.fetched_at
		WHERE devices.device_crl.crl_number <= EXCLUDED.crl_number`,
		c.DER, c.Number.String(), c.ThisUpdate.UTC(), c.NextUpdate.UTC(), c.FetchedAt.UTC())
	if err != nil {
		return fmt.Errorf("devices.device_crl: запись: %w", err)
	}
	return nil
}

// Get — сохранённый список; ErrNoCRL — его нет.
func (CRLs) Get(ctx context.Context, tx pgx.Tx) (domain.CRL, error) {
	var (
		der     []byte
		number  string
		fetched time.Time
	)
	err := tx.QueryRow(ctx, `SELECT crl_der, crl_number::text, fetched_at FROM devices.device_crl WHERE id = 1`).
		Scan(&der, &number, &fetched)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.CRL{}, ErrNoCRL
	}
	if err != nil {
		return domain.CRL{}, fmt.Errorf("devices.device_crl: чтение: %w", err)
	}
	c, err := domain.ParseCRL(der, fetched)
	if err != nil {
		return domain.CRL{}, err
	}
	if n, ok := new(big.Int).SetString(number, 10); !ok || n.Cmp(c.Number) != 0 {
		return domain.CRL{}, fmt.Errorf("devices.device_crl: номер %s не совпадает со списком", number)
	}
	return c, nil
}
