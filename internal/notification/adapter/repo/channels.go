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
	"github.com/stephenafamo/bob"
	"github.com/stephenafamo/bob/dialect/psql/dialect"
	"github.com/stephenafamo/bob/dialect/psql/sm"

	"alveola/internal/notification/adapter/repo/models"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/pg"
)

// Channels — контактные каналы notifications.contact_channels
// (0080102_notifications_contact_channels.sql; 10d/13). Методы работают в
// транзакции вызывающего с контекстом организации: организация
// аргументом не передаётся, политика RLS ограничивает строки своей.
type Channels struct{}

var _ channels.Repo = Channels{}

// NewChannels возвращает репозиторий.
func NewChannels() Channels { return Channels{} }

// activeKey — частичный уникальный индекс действующих каналов. Bob
// порождает ошибки только для ограничений, а не для индексов, поэтому имя
// сверяется здесь.
const activeKey = "contact_channels_active_key"

// active — условие «канал не отозван».
var active = models.SelectWhere.ContactChannels.VerificationStatus.NE(string(domain.StatusRevoked))

// ListActive — действующие каналы пользователя после after в порядке
// создания (идентификатор UUIDv7 упорядочен по времени).
func (Channels) ListActive(ctx context.Context, tx pgx.Tx, userID, after uuid.UUID, limit int) ([]domain.ContactChannel, error) {
	mods := []bob.Mod[*dialect.SelectQuery]{
		models.SelectWhere.ContactChannels.UserID.EQ(userID),
		active,
		sm.OrderBy(models.ContactChannels.Columns.ChannelID),
		sm.Limit(int64(limit)),
	}
	if after != uuid.Nil {
		mods = append(mods, models.SelectWhere.ContactChannels.ChannelID.GT(after))
	}
	return queryChannels(ctx, tx, mods...)
}

// ActiveOfUser — действующие каналы пользователя вида channel.
func (Channels) ActiveOfUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID, channel domain.Channel) ([]domain.ContactChannel, error) {
	return queryChannels(ctx, tx,
		models.SelectWhere.ContactChannels.UserID.EQ(userID),
		models.SelectWhere.ContactChannels.Channel.EQ(string(channel)),
		active,
		sm.OrderBy(models.ContactChannels.Columns.ChannelID),
	)
}

// FindActive — действующий канал пользователя с имитовставкой адреса mac
// (индекс contact_channels_active_key).
func (Channels) FindActive(ctx context.Context, tx pgx.Tx, userID uuid.UUID, channel domain.Channel, mac []byte) (domain.ContactChannel, bool, error) {
	rows, err := queryChannels(ctx, tx,
		models.SelectWhere.ContactChannels.UserID.EQ(userID),
		models.SelectWhere.ContactChannels.Channel.EQ(string(channel)),
		models.SelectWhere.ContactChannels.AddressHmac.EQ(mac),
		active,
	)
	if err != nil || len(rows) == 0 {
		return domain.ContactChannel{}, false, err
	}
	return rows[0], true, nil
}

// Get — канал в любом состоянии: отправка проверяет состояние сама и
// подавляет доставку по отозванному каналу с причиной.
func (Channels) Get(ctx context.Context, tx pgx.Tx, channelID uuid.UUID) (domain.ContactChannel, error) {
	r, err := models.ContactChannels.Query(
		models.SelectWhere.ContactChannels.ChannelID.EQ(channelID),
	).One(ctx, pg.Bob(tx))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ContactChannel{}, domain.ErrChannelNotFound
	}
	if err != nil {
		return domain.ContactChannel{}, fmt.Errorf("notifications.contact_channels: чтение: %w", err)
	}
	return channelOf(r), nil
}

// Lock — действующий канал пользователя под блокировкой строки до конца
// транзакции: подтверждение и удаление одного канала выполняются по
// очереди.
func (Channels) Lock(ctx context.Context, tx pgx.Tx, channelID, userID uuid.UUID) (domain.ContactChannel, error) {
	r, err := models.ContactChannels.Query(
		models.SelectWhere.ContactChannels.ChannelID.EQ(channelID),
		models.SelectWhere.ContactChannels.UserID.EQ(userID),
		active,
		sm.ForUpdate(),
	).One(ctx, pg.Bob(tx))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ContactChannel{}, domain.ErrChannelNotFound
	}
	if err != nil {
		return domain.ContactChannel{}, fmt.Errorf("notifications.contact_channels: чтение: %w", err)
	}
	return channelOf(r), nil
}

// LockActiveOfUser — действующие каналы пользователя под блокировкой
// строк до конца транзакции, по порядку идентификаторов (R1.6.3): решение
// «последний ли это канал доставки критических оповещений» принимается
// над набором, который параллельное удаление другого канала уже не
// изменит; единый порядок блокировки исключает взаимную блокировку двух
// удалений.
func (Channels) LockActiveOfUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]domain.ContactChannel, error) {
	return queryChannels(ctx, tx,
		models.SelectWhere.ContactChannels.UserID.EQ(userID),
		active,
		sm.OrderBy(models.ContactChannels.Columns.ChannelID),
		sm.ForUpdate(),
	)
}

// Insert сохраняет новый канал. Организация строки — из контекста
// транзакции (политика WITH CHECK сверяет её с тем же значением).
func (Channels) Insert(ctx context.Context, tx pgx.Tx, c domain.ContactChannel) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO notifications.contact_channels (
			channel_id, user_id, tenant_id, channel, push_provider, address_ciphertext, address_hmac,
			address_masked, verification_status, consent_version, consent_at, verified_at, revoked_at)
		VALUES ($1, $2, `+tenantFromContext+`, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		c.ID, c.UserID, string(c.Channel), nullString(string(c.PushProvider)), c.AddressCiphertext, c.AddressMAC,
		c.MaskedAddress, string(c.Status), nullString(c.ConsentVersion), nullTime(c.ConsentAt), nullTime(c.VerifiedAt),
		nullTime(c.RevokedAt))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == activeKey {
		return domain.ErrChannelExists
	}
	if err != nil {
		return fmt.Errorf("notifications.contact_channels: вставка: %w", err)
	}
	return nil
}

// Save сохраняет изменяемые поля канала. Неизменяемые (владелец, вид,
// провайдер, имитовставка и маска адреса) не трогаются.
func (Channels) Save(ctx context.Context, tx pgx.Tx, c domain.ContactChannel) error {
	tag, err := tx.Exec(ctx, `
		UPDATE notifications.contact_channels SET
			verification_status = $2, verified_at = $3, revoked_at = $4, address_ciphertext = $5
		WHERE channel_id = $1`,
		c.ID, string(c.Status), nullTime(c.VerifiedAt), nullTime(c.RevokedAt), c.AddressCiphertext)
	if err != nil {
		return fmt.Errorf("notifications.contact_channels: изменение: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrChannelNotFound
	}
	return nil
}

func queryChannels(ctx context.Context, tx pgx.Tx, mods ...bob.Mod[*dialect.SelectQuery]) ([]domain.ContactChannel, error) {
	rows, err := models.ContactChannels.Query(mods...).All(ctx, pg.Bob(tx))
	if err != nil {
		return nil, fmt.Errorf("notifications.contact_channels: чтение: %w", err)
	}
	out := make([]domain.ContactChannel, 0, len(rows))
	for _, r := range rows {
		out = append(out, channelOf(r))
	}
	return out, nil
}

// channelOf — канал из строки модели.
func channelOf(r *models.ContactChannel) domain.ContactChannel {
	return domain.ContactChannel{
		ID:                r.ChannelID,
		TenantID:          r.TenantID,
		UserID:            r.UserID,
		Channel:           domain.Channel(r.Channel),
		PushProvider:      domain.PushProvider(r.PushProvider.V),
		AddressCiphertext: r.AddressCiphertext,
		AddressMAC:        r.AddressHmac,
		MaskedAddress:     r.AddressMasked,
		Status:            domain.VerificationStatus(r.VerificationStatus),
		ConsentVersion:    r.ConsentVersion.V,
		ConsentAt:         r.ConsentAt.V.UTC(),
		VerifiedAt:        r.VerifiedAt.V.UTC(),
		RevokedAt:         r.RevokedAt.V.UTC(),
	}
}

// AnyVerified — есть ли в организации контекста подтверждённый канал вида
// channel (R2.7.3: push разрешён без настройки владельца, если подписки
// уже оформлены; неподтверждённый канал подпиской ещё не стал).
func (Channels) AnyVerified(ctx context.Context, tx pgx.Tx, channel domain.Channel) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM notifications.contact_channels
		               WHERE tenant_id = `+tenantFromContext+` AND channel = $1 AND verification_status = 'VERIFIED')`,
		string(channel)).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("notifications.contact_channels: чтение: %w", err)
	}
	return found, nil
}

// RevokeAllOfKind отзывает все действующие каналы вида channel в
// организации контекста в момент at — так же, как ContactChannel.Revoke:
// шифротекст адреса стирается (R2.7.3: выключение push организации).
// Возвращает число отозванных.
func (Channels) RevokeAllOfKind(ctx context.Context, tx pgx.Tx, channel domain.Channel, at time.Time) (int, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE notifications.contact_channels
		SET verification_status = 'REVOKED', revoked_at = $2, address_ciphertext = ''::bytea
		WHERE tenant_id = `+tenantFromContext+` AND channel = $1 AND verification_status <> 'REVOKED'`,
		string(channel), at.UTC())
	if err != nil {
		return 0, fmt.Errorf("notifications.contact_channels: отзыв: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
