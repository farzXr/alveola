package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/provisioning/app/ota"
	"alveola/internal/device/provisioning/domain"
)

// Firmware — выпуски, выкаты и состояние обновления устройств
// (devices.firmware_releases, firmware_rollouts, firmware_rollout_devices,
// device_firmware; R1.2.1). Запросы — в транзакции под ролью
// alveola_provisioner (строка И-10). SQL-строкой: набор запросов
// невелик и виден целиком, а модели bob для четырёх таблиц добавили бы
// порождённого кода больше, чем самих запросов.
type Firmware struct{}

var _ ota.Repository = Firmware{}

// LockPublish — консультативная блокировка публикации до конца
// транзакции: две одновременные публикации не обходят запрет понижения
// друг друга.
func (Firmware) LockPublish(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('firmware:publish', 0))`); err != nil {
		return fmt.Errorf("devices: блокировка публикации прошивки: %w", err)
	}
	return nil
}

const releaseColumns = `release_id, version_major, version_minor, version_patch, secure_version, sha256,
	size_bytes, object_key, signer_key_digest, idf_version`

func scanRelease(row pgx.Row) (domain.Release, error) {
	var r domain.Release
	err := row.Scan(&r.ID, &r.Version.Major, &r.Version.Minor, &r.Version.Patch, &r.SecureVersion, &r.SHA256,
		&r.Size, &r.ObjectKey, &r.SignerKeyDigest, &r.IDFVersion)
	return r, err
}

// Releases — все опубликованные выпуски, новые первыми.
func (Firmware) Releases(ctx context.Context, tx pgx.Tx) ([]domain.Release, error) {
	rows, err := tx.Query(ctx, `SELECT `+releaseColumns+` FROM devices.firmware_releases
		ORDER BY version_major DESC, version_minor DESC, version_patch DESC`)
	if err != nil {
		return nil, fmt.Errorf("devices.firmware_releases: перечень: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Release, error) { return scanRelease(r) })
	if err != nil {
		return nil, fmt.Errorf("devices.firmware_releases: перечень: %w", err)
	}
	return out, nil
}

// Release — выпуск по идентификатору; false — его нет.
func (Firmware) Release(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Release, bool, error) {
	r, err := scanRelease(tx.QueryRow(ctx, `SELECT `+releaseColumns+` FROM devices.firmware_releases
		WHERE release_id = $1`, id))
	return found(r, err, "devices.firmware_releases: выпуск")
}

// ReleaseByVersion — выпуск версии v; false — его нет.
func (Firmware) ReleaseByVersion(ctx context.Context, tx pgx.Tx, v domain.Version) (domain.Release, bool, error) {
	r, err := scanRelease(tx.QueryRow(ctx, `SELECT `+releaseColumns+` FROM devices.firmware_releases
		WHERE version_major = $1 AND version_minor = $2 AND version_patch = $3`, v.Major, v.Minor, v.Patch))
	return found(r, err, "devices.firmware_releases: выпуск версии")
}

// InsertRelease записывает опубликованный выпуск.
func (Firmware) InsertRelease(ctx context.Context, tx pgx.Tx, r domain.Release, at time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO devices.firmware_releases (release_id, version, version_major, version_minor, version_patch,
		    secure_version, sha256, size_bytes, object_key, signer_key_digest, idf_version, published_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		r.ID, r.Version.String(), r.Version.Major, r.Version.Minor, r.Version.Patch, r.SecureVersion, r.SHA256,
		r.Size, r.ObjectKey, r.SignerKeyDigest, r.IDFVersion, at.UTC())
	if err != nil {
		return fmt.Errorf("devices.firmware_releases: запись: %w", err)
	}
	return nil
}

const rolloutColumns = `rollout_id, release_id, state, percent, max_failures, coalesce(max_failure_percent, 0),
	coalesce(pause_reason, '')`

func scanRollout(row pgx.Row) (domain.Rollout, error) {
	var r domain.Rollout
	err := row.Scan(&r.ID, &r.ReleaseID, &r.State, &r.Percent, &r.MaxFailures, &r.MaxFailurePercent, &r.PauseReason)
	return r, err
}

// ActiveRollout — выкат в состоянии RUNNING или PAUSED (не больше одного,
// firmware_rollouts_active_key); lock — с блокировкой строки до конца
// транзакции (изменение выката, порог отказов).
func (Firmware) ActiveRollout(ctx context.Context, tx pgx.Tx, lock bool) (domain.Rollout, bool, error) {
	q := `SELECT ` + rolloutColumns + ` FROM devices.firmware_rollouts WHERE state IN ('RUNNING', 'PAUSED')`
	if lock {
		q += ` FOR UPDATE`
	}
	r, err := scanRollout(tx.QueryRow(ctx, q))
	return found(r, err, "devices.firmware_rollouts: активный выкат")
}

// Rollout — выкат по идентификатору (lock — с блокировкой строки).
func (Firmware) Rollout(ctx context.Context, tx pgx.Tx, id uuid.UUID, lock bool) (domain.Rollout, bool, error) {
	q := `SELECT ` + rolloutColumns + ` FROM devices.firmware_rollouts WHERE rollout_id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	r, err := scanRollout(tx.QueryRow(ctx, q, id))
	return found(r, err, "devices.firmware_rollouts: выкат")
}

// InsertRollout записывает новый выкат.
func (Firmware) InsertRollout(ctx context.Context, tx pgx.Tx, r domain.Rollout, at time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO devices.firmware_rollouts (rollout_id, release_id, state, percent, max_failures, max_failure_percent,
		    pause_reason, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, nullif($6, 0), nullif($7, ''), $8, $8)`,
		r.ID, r.ReleaseID, string(r.State), r.Percent, r.MaxFailures, r.MaxFailurePercent, string(r.PauseReason), at.UTC())
	if err != nil {
		return fmt.Errorf("devices.firmware_rollouts: запись: %w", err)
	}
	return nil
}

// UpdateRollout сохраняет состояние, долю, пороги и причину остановки.
func (Firmware) UpdateRollout(ctx context.Context, tx pgx.Tx, r domain.Rollout, at time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE devices.firmware_rollouts
		SET state = $2, percent = $3, max_failures = $4, max_failure_percent = nullif($5, 0),
		    pause_reason = nullif($6, ''), updated_at = $7
		WHERE rollout_id = $1`,
		r.ID, string(r.State), r.Percent, r.MaxFailures, r.MaxFailurePercent, string(r.PauseReason), at.UTC())
	if err != nil {
		return fmt.Errorf("devices.firmware_rollouts: изменение: %w", err)
	}
	return nil
}

// AddRolloutDevices пополняет явную группу выката. Устройство, которого
// нет в реестре, — ota.ErrUnknownDevice (внешний ключ).
func (Firmware) AddRolloutDevices(ctx context.Context, tx pgx.Tx, rolloutID uuid.UUID, ids []uuid.UUID) error {
	for _, id := range ids {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM devices.devices WHERE device_id = $1)`, id).
			Scan(&exists); err != nil {
			return fmt.Errorf("devices.devices: устройство группы: %w", err)
		}
		if !exists {
			return fmt.Errorf("%w: %s", ota.ErrUnknownDevice, id)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO devices.firmware_rollout_devices (rollout_id, device_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, rolloutID, id); err != nil {
			return fmt.Errorf("devices.firmware_rollout_devices: запись: %w", err)
		}
	}
	return nil
}

// DevicesBySerial — устройства реестра по серийным номерам партии
// (R1.8.5): номер → device_id; номеров, которых в реестре нет, в ответе
// нет.
func (Firmware) DevicesBySerial(ctx context.Context, tx pgx.Tx, serials []string) (map[string]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT serial_number, device_id FROM devices.devices WHERE serial_number = ANY($1)`, serials)
	if err != nil {
		return nil, fmt.Errorf("devices.devices: устройства партии: %w", err)
	}
	defer rows.Close()
	out := make(map[string]uuid.UUID, len(serials))
	for rows.Next() {
		var (
			serial string
			id     uuid.UUID
		)
		if err := rows.Scan(&serial, &id); err != nil {
			return nil, fmt.Errorf("devices.devices: устройства партии: %w", err)
		}
		out[serial] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("devices.devices: устройства партии: %w", err)
	}
	return out, nil
}

// RolledOutSecureVersion — наибольший secure_version выпусков, которые
// выкатывались хоть раз (любой выкат, в том числе отменённый: часть
// устройств могла успеть принять образ); false — выкатов не было.
func (Firmware) RolledOutSecureVersion(ctx context.Context, tx pgx.Tx) (int, bool, error) {
	var sv *int
	if err := tx.QueryRow(ctx, `
		SELECT max(r.secure_version) FROM devices.firmware_releases r
		JOIN devices.firmware_rollouts o ON o.release_id = r.release_id`).Scan(&sv); err != nil {
		return 0, false, fmt.Errorf("devices.firmware_releases: выкаченный secure_version: %w", err)
	}
	if sv == nil {
		return 0, false, nil
	}
	return *sv, true, nil
}

// InGroup — устройство в явной группе выката.
func (Firmware) InGroup(ctx context.Context, tx pgx.Tx, rolloutID, deviceID uuid.UUID) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM devices.firmware_rollout_devices
		WHERE rollout_id = $1 AND device_id = $2)`, rolloutID, deviceID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("devices.firmware_rollout_devices: проверка: %w", err)
	}
	return ok, nil
}

// GroupSize — размер явной группы выката.
func (Firmware) GroupSize(ctx context.Context, tx pgx.Tx, rolloutID uuid.UUID) (int, error) {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM devices.firmware_rollout_devices WHERE rollout_id = $1`,
		rolloutID).Scan(&n); err != nil {
		return 0, fmt.Errorf("devices.firmware_rollout_devices: размер группы: %w", err)
	}
	return n, nil
}

// ReportVersion записывает версию, которую устройство сообщило при
// проверке обновления; строка состояния появляется при первой проверке.
func (Firmware) ReportVersion(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, version string, at time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO devices.device_firmware (device_id, reported_version, reported_at, updated_at)
		VALUES ($1, $2, $3, $3)
		ON CONFLICT (device_id) DO UPDATE SET reported_version = EXCLUDED.reported_version,
		    reported_at = EXCLUDED.reported_at`,
		deviceID, version, at.UTC())
	if err != nil {
		return fmt.Errorf("devices.device_firmware: версия устройства: %w", err)
	}
	return nil
}

// DeviceUpdate — состояние обновления устройства с блокировкой строки;
// false — устройство ещё не проверяло обновление.
func (Firmware) DeviceUpdate(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (domain.DeviceUpdate, bool, error) {
	var (
		u       domain.DeviceUpdate
		rollout *uuid.UUID
		state   *string
		lastErr *string
	)
	err := tx.QueryRow(ctx, `
		SELECT device_id, rollout_id, state, attempts, last_error FROM devices.device_firmware
		WHERE device_id = $1 FOR UPDATE`, deviceID).Scan(&u.DeviceID, &rollout, &state, &u.Attempts, &lastErr)
	if rollout != nil {
		u.RolloutID = *rollout
	}
	if state != nil {
		u.State = domain.UpdateState(*state)
	}
	if lastErr != nil {
		u.LastError = *lastErr
	}
	return found(u, err, "devices.device_firmware: состояние устройства")
}

// SaveDeviceUpdate сохраняет участие устройства в выкате (строка есть:
// её создаёт ReportVersion при проверке).
func (Firmware) SaveDeviceUpdate(ctx context.Context, tx pgx.Tx, u domain.DeviceUpdate, at time.Time) error {
	tag, err := tx.Exec(ctx, `
		UPDATE devices.device_firmware
		SET rollout_id = $2, state = $3, attempts = $4, last_error = nullif($5, ''), updated_at = $6
		WHERE device_id = $1`,
		u.DeviceID, u.RolloutID, string(u.State), u.Attempts, u.LastError, at.UTC())
	if err != nil {
		return fmt.Errorf("devices.device_firmware: изменение: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("devices.device_firmware: нет строки устройства %s", u.DeviceID)
	}
	return nil
}

// CountFinalFailures — отказы выката, учитываемые в порог остановки
// (domain.FinalFailure).
func (Firmware) CountFinalFailures(ctx context.Context, tx pgx.Tx, rolloutID uuid.UUID, maxAttempts int) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `
		SELECT count(*) FROM devices.device_firmware
		WHERE rollout_id = $1 AND (state = 'ROLLED_BACK' OR (state = 'FAILED' AND attempts >= $2))`,
		rolloutID, maxAttempts).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("devices.device_firmware: отказы выката: %w", err)
	}
	return n, nil
}

// Summary — число устройств выката по состояниям.
func (Firmware) Summary(ctx context.Context, tx pgx.Tx, rolloutID uuid.UUID) (map[domain.UpdateState]int, error) {
	rows, err := tx.Query(ctx, `SELECT state, count(*) FROM devices.device_firmware WHERE rollout_id = $1 GROUP BY state`,
		rolloutID)
	if err != nil {
		return nil, fmt.Errorf("devices.device_firmware: сводка выката: %w", err)
	}
	defer rows.Close()
	out := map[domain.UpdateState]int{}
	for rows.Next() {
		var (
			s string
			n int
		)
		if err := rows.Scan(&s, &n); err != nil {
			return nil, fmt.Errorf("devices.device_firmware: сводка выката: %w", err)
		}
		out[domain.UpdateState(s)] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("devices.device_firmware: сводка выката: %w", err)
	}
	return out, nil
}

// found — результат чтения одной строки: нет строки — false без ошибки.
func found[T any](v T, err error, what string) (T, bool, error) {
	var zero T
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, false, nil
	}
	if err != nil {
		return zero, false, fmt.Errorf("%s: %w", what, err)
	}
	return v, true, nil
}
