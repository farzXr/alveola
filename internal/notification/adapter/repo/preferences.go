package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/domain"
	"alveola/internal/notification/domain/prefs"
)

// Preferences — предпочтения оповещений notifications.notification_preferences
// (1060401_notifications_preferences.sql; R1.6.4). Методы работают в
// транзакции вызывающего с контекстом организации. SQL-строкой: окно
// хранится колонками time, и построитель Bob дал бы тот же текст длиннее
// с преобразованиями времени суток.
type Preferences struct{}

// NewPreferences возвращает репозиторий.
func NewPreferences() Preferences { return Preferences{} }

// preferenceColumns — колонки строки в порядке scanPreferences. Время
// окна — текстом «ЧЧ:ММ»: в домене окно — местное время, а не момент.
const preferenceColumns = `user_id, enabled_channels, to_char(dnd_from, 'HH24:MI'), to_char(dnd_to, 'HH24:MI'),
	dnd_timezone, critical_channel_during_dnd`

// Get — предпочтения пользователя userID; found = false — строки нет
// (действуют значения по умолчанию).
func (Preferences) Get(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (prefs.Preferences, bool, error) {
	_, p, err := scanPreferences(tx.QueryRow(ctx, `
		SELECT `+preferenceColumns+` FROM notifications.notification_preferences WHERE user_id = $1`, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return prefs.Preferences{}, false, nil
	}
	if err != nil {
		return prefs.Preferences{}, false, fmt.Errorf("notifications.notification_preferences: чтение: %w", err)
	}
	return p, true, nil
}

// OfUsers — предпочтения пользователей users, у которых есть строка
// (отбор адресатов тревоги — один запрос на тревогу).
func (Preferences) OfUsers(ctx context.Context, tx pgx.Tx, users []uuid.UUID) (map[uuid.UUID]prefs.Preferences, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+preferenceColumns+` FROM notifications.notification_preferences WHERE user_id = ANY($1)`, users)
	if err != nil {
		return nil, fmt.Errorf("notifications.notification_preferences: чтение: %w", err)
	}
	defer rows.Close()
	out := make(map[uuid.UUID]prefs.Preferences, len(users))
	for rows.Next() {
		id, p, err := scanPreferences(rows)
		if err != nil {
			return nil, fmt.Errorf("notifications.notification_preferences: разбор: %w", err)
		}
		out[id] = p
	}
	return out, rows.Err()
}

// Upsert записывает предпочтения пользователя userID в момент at.
// Организация строки — из контекста транзакции.
func (Preferences) Upsert(ctx context.Context, tx pgx.Tx, userID uuid.UUID, p prefs.Preferences, at time.Time) error {
	channels := make([]string, len(p.EnabledChannels))
	for i, c := range p.EnabledChannels {
		channels[i] = string(c)
	}
	raw, err := json.Marshal(channels)
	if err != nil {
		return fmt.Errorf("notifications.notification_preferences: каналы: %w", err)
	}
	var from, to, tz *string
	if p.DND != nil {
		f, t, z := p.DND.FromClock(), p.DND.ToClock(), p.DND.Timezone
		from, to, tz = &f, &t, &z
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO notifications.notification_preferences (tenant_id, user_id, enabled_channels, dnd_from, dnd_to,
		                                                    dnd_timezone, critical_channel_during_dnd, updated_at)
		VALUES (`+tenantFromContext+`, $1, $2, $3::time, $4::time, $5, $6, $7)
		ON CONFLICT (tenant_id, user_id) DO UPDATE
		SET enabled_channels = EXCLUDED.enabled_channels, dnd_from = EXCLUDED.dnd_from, dnd_to = EXCLUDED.dnd_to,
		    dnd_timezone = EXCLUDED.dnd_timezone, critical_channel_during_dnd = EXCLUDED.critical_channel_during_dnd,
		    updated_at = EXCLUDED.updated_at`,
		userID, raw, from, to, tz, string(p.CriticalChannelDuringDND), at.UTC())
	if err != nil {
		return fmt.Errorf("notifications.notification_preferences: запись: %w", err)
	}
	return nil
}

// Lock сериализует изменения предпочтений пользователя до конца
// транзакции: сверка If-Match и запись — без гонки двух изменений.
// Консультативная блокировка, а не FOR UPDATE: строки у пользователя,
// ни разу не менявшего настройки, ещё нет, и FOR UPDATE ничего бы не
// заблокировал — два первых изменения по одной версии прошли бы оба.
func (Preferences) Lock(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('notification_preferences:' || $1::text, 0))`,
		userID)
	if err != nil {
		return fmt.Errorf("notifications.notification_preferences: блокировка: %w", err)
	}
	return nil
}

// DeleteOfUser удаляет предпочтения пользователя (исключение участника и
// уничтожение данных субъекта: «удаление его настроек», 06, раздел 3).
func (Preferences) DeleteOfUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM notifications.notification_preferences WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("notifications.notification_preferences: удаление: %w", err)
	}
	return nil
}

// scanPreferences разбирает строку колонок preferenceColumns.
func scanPreferences(row pgx.Row) (uuid.UUID, prefs.Preferences, error) {
	var (
		id           uuid.UUID
		raw          []byte
		from, to, tz *string
		critical     string
		channels     []string
		p            prefs.Preferences
	)
	if err := row.Scan(&id, &raw, &from, &to, &tz, &critical); err != nil {
		return uuid.Nil, prefs.Preferences{}, err
	}
	if err := json.Unmarshal(raw, &channels); err != nil {
		return uuid.Nil, prefs.Preferences{}, err
	}
	p.EnabledChannels = make([]domain.Channel, 0, len(channels))
	for _, c := range channels {
		p.EnabledChannels = append(p.EnabledChannels, domain.Channel(strings.ToUpper(c)))
	}
	p.CriticalChannelDuringDND = domain.Channel(critical)
	if from != nil && to != nil && tz != nil {
		w, err := prefs.NewDNDWindow(*from, *to, *tz)
		if err != nil {
			return uuid.Nil, prefs.Preferences{}, err
		}
		p.DND = &w
	}
	return id, p, nil
}
