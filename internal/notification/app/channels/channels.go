// Package channels — контактные каналы пользователей (C4 L4
// 10d/13-contact-channel-manager.puml; FR-28a, FR-28c, US-611).
//
// Адрес канала существует открытым текстом только на входе (запрос
// добавления, адрес учётной записи участника) и в момент отправки; в
// базе — три производных: шифротекст ключом организации
// (platform/crypto.TenantKeys), имитовставка с ключом crypto.hmac_key
// (поиск дубликатов без расшифровки) и маска (интерфейс, журнал).
//
// Канал EMAIL — адрес учётной записи участника организации, то есть
// гарантированный канал оповещений (решение Р-6). Через API он не
// добавляется: модуль заводит его сам по участнику (SyncAccountEmail) —
// при первом обращении к перечню каналов, при отборе адресатов и по
// событию добавления участника. Подтверждён он изначально: владение
// адресом подтверждает провайдер идентификации (письмо подтверждения
// владельца, FR-5) либо ссылка приглашения, пришедшая на этот адрес
// (FR-7).
//
// Остальные каналы (push, с R3 — SMS) добавляет пользователь, и они
// подтверждаются кодом, отправленным по самому каналу (10d/13, Verifier:
// код хранится имитовставкой, одноразовый, 15 минут, не более 5 попыток).
// Способ доставки канала — Provider; провайдеры подключает сборка
// (Web Push — R0.8.6).
package channels

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	tenantport "alveola/internal/tenant/port"
)

// Repo — хранилище контактных каналов (notifications.contact_channels;
// реализация — internal/notification/adapter/repo). Методы работают в
// транзакции вызывающего с контекстом организации.
type Repo interface {
	// ListActive — действующие каналы пользователя после канала after
	// (uuid.Nil — с начала) в порядке создания, не больше limit.
	ListActive(ctx context.Context, tx pgx.Tx, userID, after uuid.UUID, limit int) ([]domain.ContactChannel, error)
	// ActiveOfUser — действующие каналы пользователя вида channel.
	ActiveOfUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID, channel domain.Channel) ([]domain.ContactChannel, error)
	// FindActive — действующий канал пользователя вида channel с
	// имитовставкой адреса mac.
	FindActive(ctx context.Context, tx pgx.Tx, userID uuid.UUID, channel domain.Channel, mac []byte) (domain.ContactChannel, bool, error)
	// Get — канал channelID в любом состоянии (в том числе отозванный);
	// domain.ErrChannelNotFound — его нет.
	Get(ctx context.Context, tx pgx.Tx, channelID uuid.UUID) (domain.ContactChannel, error)
	// Lock — действующий канал channelID пользователя userID под
	// блокировкой строки; domain.ErrChannelNotFound — его нет.
	Lock(ctx context.Context, tx pgx.Tx, channelID, userID uuid.UUID) (domain.ContactChannel, error)
	// LockActiveOfUser — все действующие каналы пользователя под
	// блокировкой строк в порядке идентификаторов (удаление, R1.6.3).
	LockActiveOfUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]domain.ContactChannel, error)
	// Insert сохраняет новый канал; domain.ErrChannelExists — у
	// пользователя уже есть действующий канал с той же имитовставкой.
	Insert(ctx context.Context, tx pgx.Tx, c domain.ContactChannel) error
	// Save сохраняет изменяемые поля канала: состояние подтверждения,
	// моменты подтверждения и отзыва, шифротекст.
	Save(ctx context.Context, tx pgx.Tx, c domain.ContactChannel) error
	// AnyVerified — есть ли в организации подтверждённый канал вида channel
	// (R2.7.3).
	AnyVerified(ctx context.Context, tx pgx.Tx, channel domain.Channel) (bool, error)
	// RevokeAllOfKind отзывает все действующие каналы вида channel в
	// организации в момент at и возвращает их число (R2.7.3).
	RevokeAllOfKind(ctx context.Context, tx pgx.Tx, channel domain.Channel, at time.Time) (int, error)
}

// Policies — настройка push организации (notifications.push_policies;
// реализация — internal/notification/adapter/repo; R2.7.3, EN-R2.7c).
// Методы работают в транзакции вызывающего с контекстом организации.
type Policies interface {
	// Get — настройка организации; found = false — владелец не решал.
	Get(ctx context.Context, tx pgx.Tx) (domain.PushPolicy, bool, error)
	// Upsert записывает настройку.
	Upsert(ctx context.Context, tx pgx.Tx, p domain.PushPolicy) error
	// Lock сериализует изменение настройки (shared = false) и добавление
	// push-канала (shared = true) в организации до конца транзакции.
	Lock(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, shared bool) error
}

// Keys — шифрование ключом организации (*crypto.TenantKeys). Методы
// открывают собственную транзакцию: вызываются вне транзакции
// вызывающего.
type Keys interface {
	Seal(ctx context.Context, tenantID uuid.UUID, plaintext, aad []byte) ([]byte, error)
	Open(ctx context.Context, tenantID uuid.UUID, sealed, aad []byte) ([]byte, error)
}

// MAC — имитовставка с ключом crypto.hmac_key (*crypto.MAC).
type MAC interface {
	Sum(msg []byte) []byte
	Equal(a, b []byte) bool
}

// Codes — коды подтверждения (Redis; реализация —
// internal/notification/adapter/cache). Хранится имитовставка кода, не
// код.
type Codes interface {
	Put(ctx context.Context, channelID uuid.UUID, codeMAC []byte, ttl time.Duration) error
	// Get — имитовставка действующего кода; ok = false — кода нет или он
	// просрочен.
	Get(ctx context.Context, channelID uuid.UUID) (codeMAC []byte, ok bool, err error)
	Delete(ctx context.Context, channelID uuid.UUID) error
}

// Attempts — ограничение частоты (*ratelimit.Limiter).
type Attempts interface {
	Take(ctx context.Context, keys ...ratelimit.Key) (ratelimit.Decision, error)
	Reset(ctx context.Context, names ...string) error
}

// Members — участники организации (порт модуля tenant): адрес учётной
// записи участника.
type Members interface {
	ListMembers(ctx context.Context, req tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error)
}

// Provider — способ доставки канала, добавляемого пользователем: проверка
// и каноническая форма адреса, маска, ключ поиска дубликатов и отправка
// кода подтверждения по самому каналу. Реализации — адаптеры каналов
// (Web Push — internal/notification/adapter/push, R0.8.6).
type Provider interface {
	// Normalize — адрес в канонической форме; неверный адрес — ошибка с
	// пояснением для человека (без самого адреса).
	Normalize(address string) (string, error)
	// DedupKey — часть канонического адреса, по которой ищутся дубликаты
	// (у push-подписки — адрес службы push, а не ключи шифрования).
	DedupKey(normalized string) string
	// Mask — адрес по маске для интерфейса и журнала доставки.
	Mask(normalized string) string
	// SendCode отправляет код подтверждения канала c по адресу
	// normalized.
	SendCode(ctx context.Context, c domain.ContactChannel, normalized, code string) error
}

// ProviderKey — канал и провайдер push (у остальных каналов провайдер
// пуст).
type ProviderKey struct {
	Channel domain.Channel
	Push    domain.PushProvider
}

// Параметры подтверждения (10d/13, Verifier).
const (
	// codeTTL — срок действия кода.
	codeTTL = 15 * time.Minute
	// codeDigits — длина кода: шесть цифр; перебор закрывает предел попыток.
	codeDigits = 6
)

var (
	// verifyLimit — не более 5 попыток ввода кода за 15 минут: иначе
	// шестизначный код подбирается перебором, а успешный подбор —
	// подписка атакующего на оповещения чужой организации (10d/13).
	verifyLimit = ratelimit.Limit{Max: 5, Window: codeTTL}
	// issueLimit — не более 5 отправок кода в час на канал: повторное
	// добавление того же адреса не превращает платформу в рассыльщика.
	issueLimit = ratelimit.Limit{Max: 5, Window: time.Hour}
)

// Ограничения перечня.
const (
	defaultLimit = 50
	maxLimit     = 200
	// membersPage — размер страницы перечня участников при поиске адреса
	// учётной записи.
	membersPage = 200
)

// Deps — зависимости Manager.
type Deps struct {
	Pool     *pg.Pool
	Repo     Repo
	Keys     Keys
	MAC      MAC
	Codes    Codes
	Attempts Attempts
	Members  Members
	// Providers — подключённые способы доставки; канал без провайдера
	// добавить нельзя.
	Providers map[ProviderKey]Provider
	// VAPIDPublicKey — публичный ключ сервера приложения Web Push
	// (webpush.vapid_public_key): его получает клиент (GetPushConfig).
	VAPIDPublicKey string
	Clock          clock.Clock
	// Preferences — удаление предпочтений оповещений вместе с каналами
	// пользователя (R1.6.4); nil — предпочтений нет.
	Preferences PreferenceEraser
	// Policies — настройка push организации (R2.7.3, EN-R2.7c); nil —
	// выключателя нет и push разрешён всегда (наборы тестов модуля, не
	// проверяющие выключатель). Сборка serve задаёт его всегда.
	Policies Policies
}

// PreferenceEraser — удаление предпочтений оповещений пользователя в
// транзакции вызывающего (internal/notification/adapter/repo.Preferences).
type PreferenceEraser interface {
	DeleteOfUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error
}

// Manager — менеджер контактных каналов (10d/13, Manager). Реализует
// методы каналов порта port.Notifications.
type Manager struct {
	d Deps
}

// New собирает менеджер.
func New(d Deps) *Manager {
	if d.Providers == nil {
		d.Providers = map[ProviderKey]Provider{}
	}
	return &Manager{d: d}
}

// Ошибки входа.
var (
	errEmailNotAdded   = errors.New("notification: адрес учётной записи через API не добавляется")
	errNoProvider      = errors.New("notification: способ доставки канала не подключён")
	errTooManyAttempts = errors.New("notification: исчерпаны попытки ввода кода")
	errTooManyCodes    = errors.New("notification: исчерпан предел отправки кодов")
	errSendCode        = errors.New("notification: код подтверждения не отправлен")
)

// AddContactChannel — port.Notifications.
func (m *Manager) AddContactChannel(ctx context.Context, req port.AddContactChannelRequest) (port.AddContactChannelResponse, error) {
	p, err := m.provider(req.Channel, req.PushProvider)
	if err != nil {
		return port.AddContactChannelResponse{}, err
	}
	// Push — канал с трансграничной передачей (NFR-COMPL-2): включить его
	// можно, только приняв предупреждение действующей версии
	// (NFR-COMPL-3, US-903); версия и момент принятия хранятся в канале.
	if req.Channel == domain.ChannelPush && req.ConsentVersion != port.CrossBorderNoticeVersion {
		return port.AddContactChannelResponse{}, apperr.InvalidInput(apperr.Violation{Pointer: "/consentVersion",
			Detail: "Чтобы включить push, примите предупреждение о трансграничной передаче (версия " +
				port.CrossBorderNoticeVersion + ").", Code: "consent-required"})
	}
	// Выключатель организации (R2.7.3, EN-R2.7c): проверка до разбора
	// адреса — понятный отказ раньше ошибки формата. Повторная проверка
	// — в транзакции вставки, под блокировкой настройки.
	if req.Channel == domain.ChannelPush {
		if err := m.d.Pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
			return m.pushAllowed(ctx, tx)
		}); err != nil {
			return port.AddContactChannelResponse{}, err
		}
	}
	normalized, err := p.Normalize(req.Address)
	if err != nil {
		return port.AddContactChannelResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/address", Detail: err.Error(), Code: "invalid-address"})
	}
	mac := m.mac(req.TenantID, req.Channel, p.DedupKey(normalized))

	existing, found, err := m.findActive(ctx, req.TenantID, req.UserID, req.Channel, mac)
	if err != nil {
		return port.AddContactChannelResponse{}, err
	}
	if !found {
		id, err := uuid.NewV7()
		if err != nil {
			return port.AddContactChannelResponse{}, fmt.Errorf("notification: идентификатор канала: %w", err)
		}
		sealed, err := m.d.Keys.Seal(ctx, req.TenantID, []byte(normalized), addressAAD(id))
		if err != nil {
			return port.AddContactChannelResponse{}, fmt.Errorf("notification: шифрование адреса: %w", err)
		}
		c := domain.ContactChannel{
			ID: id, TenantID: req.TenantID, UserID: req.UserID, Channel: req.Channel, PushProvider: req.PushProvider,
			AddressCiphertext: sealed, AddressMAC: mac, MaskedAddress: p.Mask(normalized), Status: domain.StatusPending,
		}
		if req.ConsentVersion != "" {
			c.ConsentVersion, c.ConsentAt = req.ConsentVersion, m.d.Clock.Now()
		}
		existing, err = m.insert(ctx, c)
		if err != nil {
			return port.AddContactChannelResponse{}, err
		}
	}
	if existing.Status == domain.StatusPending {
		if err := m.issueCode(ctx, p, existing, normalized); err != nil {
			return port.AddContactChannelResponse{}, err
		}
	}
	return port.AddContactChannelResponse{Channel: info(existing)}, nil
}

// VerifyContactChannel — port.Notifications.
func (m *Manager) VerifyContactChannel(ctx context.Context, req port.VerifyContactChannelRequest) (port.VerifyContactChannelResponse, error) {
	c, err := m.get(ctx, req.TenantID, req.UserID, req.ChannelID)
	if err != nil {
		return port.VerifyContactChannelResponse{}, err
	}
	if c.Status == domain.StatusVerified {
		return port.VerifyContactChannelResponse{Channel: info(c)}, nil
	}
	attempts := verifyKey(c.ID)
	d, err := m.d.Attempts.Take(ctx, ratelimit.Key{Name: attempts, Limit: verifyLimit})
	if err != nil {
		return port.VerifyContactChannelResponse{}, apperr.Wrap(apperr.Unavailable, err)
	}
	if !d.Allowed {
		return port.VerifyContactChannelResponse{}, apperr.Limited(limitOf(d), errTooManyAttempts)
	}
	want, ok, err := m.d.Codes.Get(ctx, c.ID)
	if err != nil {
		return port.VerifyContactChannelResponse{}, apperr.Wrap(apperr.Unavailable, err)
	}
	if !ok || !m.d.MAC.Equal(want, m.codeMAC(c.ID, req.VerificationCode)) {
		return port.VerifyContactChannelResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/code", Detail: "Код неверен или просрочен.", Code: "invalid-code"})
	}
	err = m.d.Pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		locked, err := m.d.Repo.Lock(ctx, tx, c.ID, req.UserID)
		if err != nil {
			return err
		}
		if locked.Status == domain.StatusPending {
			locked.Verify(m.d.Clock.Now())
			if err := m.d.Repo.Save(ctx, tx, locked); err != nil {
				return err
			}
		}
		c = locked
		return nil
	})
	if err != nil {
		return port.VerifyContactChannelResponse{}, notFound(err)
	}
	// Код одноразовый; счётчик попыток после успеха больше не нужен.
	// Отказ Redis здесь не отменяет подтверждения: код истечёт сам.
	_ = m.d.Codes.Delete(ctx, c.ID)       //nolint:errcheck // код истекает по сроку
	_ = m.d.Attempts.Reset(ctx, attempts) //nolint:errcheck // окно истекает по сроку
	return port.VerifyContactChannelResponse{Channel: info(c)}, nil
}

// ListContactChannels — port.Notifications. Адрес учётной записи
// заводится до чтения перечня, если его ещё нет: перечень каналов без
// гарантированного канала вводил бы пользователя в заблуждение.
func (m *Manager) ListContactChannels(ctx context.Context, req port.ListContactChannelsRequest) (port.ListContactChannelsResponse, error) {
	after, ok := cursor(req.Page.Cursor)
	if !ok {
		// Курсор не выдавался этим методом — продолжения нет: ответ 400 у
		// операции контракт не описывает.
		return port.ListContactChannelsResponse{Channels: []port.ContactChannel{}}, nil
	}
	limit := int(req.Page.Limit)
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	if after == uuid.Nil {
		if err := m.SyncMember(ctx, req.TenantID, req.UserID); err != nil {
			return port.ListContactChannelsResponse{}, err
		}
	}
	var rows []domain.ContactChannel
	err := m.d.Pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) (err error) {
		rows, err = m.d.Repo.ListActive(ctx, tx, req.UserID, after, limit+1)
		return err
	})
	if err != nil {
		return port.ListContactChannelsResponse{}, err
	}
	out := port.ListContactChannelsResponse{Channels: make([]port.ContactChannel, 0, min(len(rows), limit))}
	if len(rows) > limit {
		rows = rows[:limit]
		out.Page.NextCursor = rows[limit-1].ID.String()
	}
	for _, c := range rows {
		out.Channels = append(out.Channels, info(c))
	}
	return out, nil
}

// RemoveContactChannel — port.Notifications (FR-28a, FR-28b; US-610).
// Все действующие каналы пользователя блокируются, и решение принимается
// над этим набором (domain.CheckRemoval): адрес учётной записи и последний
// подтверждённый канал доставки критических оповещений не удаляются —
// apperr.Conflict с пояснением. Блокировка всего набора нужна потому, что
// два одновременных удаления двух последних каналов иначе прошли бы оба:
// каждое видело бы второй канал ещё действующим.
func (m *Manager) RemoveContactChannel(ctx context.Context, req port.RemoveContactChannelRequest) (port.RemoveContactChannelResponse, error) {
	err := m.d.Pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		all, err := m.d.Repo.LockActiveOfUser(ctx, tx, req.UserID)
		if err != nil {
			return err
		}
		switch err := domain.CheckRemoval(all, req.ChannelID); {
		case errors.Is(err, domain.ErrAccountEmailChannel):
			return apperr.Explained(apperr.Conflict, err,
				"Адрес электронной почты учётной записи — гарантированный канал оповещений; удалить его нельзя.")
		case errors.Is(err, domain.ErrLastCriticalChannel):
			return apperr.Explained(apperr.Conflict, err,
				"Это последний подтверждённый канал доставки критических оповещений: без него критические тревоги "+
					"не дойдут. Сначала добавьте и подтвердите другой канал.")
		case err != nil:
			return err
		}
		for _, c := range all {
			if c.ID == req.ChannelID {
				c.Revoke(m.d.Clock.Now())
				return m.d.Repo.Save(ctx, tx, c)
			}
		}
		return domain.ErrChannelNotFound
	})
	if err != nil {
		return port.RemoveContactChannelResponse{}, notFound(err)
	}
	return port.RemoveContactChannelResponse{Removed: true}, nil
}

// Address — канал channelID и его адрес в открытом виде: для адаптера
// канала в момент отправки (единственное место, где адрес
// расшифровывается; 06-data-contracts.md, раздел 4.1). Адрес — только у
// подтверждённого канала; у неподтверждённого и отозванного — пусто, и
// доставка подавляется (10d/13: «Доставка идёт ТОЛЬКО на Verified»).
// Канала нет — domain.ErrChannelNotFound.
func (m *Manager) Address(ctx context.Context, tenantID, channelID uuid.UUID) (domain.ContactChannel, string, error) {
	var c domain.ContactChannel
	err := m.d.Pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) (err error) {
		c, err = m.d.Repo.Get(ctx, tx, channelID)
		return err
	})
	if err != nil || c.Status != domain.StatusVerified {
		return c, "", err
	}
	plain, err := m.d.Keys.Open(ctx, tenantID, c.AddressCiphertext, addressAAD(c.ID))
	if err != nil {
		return c, "", fmt.Errorf("notification: расшифровка адреса канала: %w", err)
	}
	return c, string(plain), nil
}

// RevokeGone отзывает канал channelID, адреса которого больше нет:
// служба push ответила, что подписка отменена (404, 410; R0.8.6).
// Отозванный и несуществующий — ничего не делает.
func (m *Manager) RevokeGone(ctx context.Context, tenantID, channelID uuid.UUID) error {
	return m.d.Pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		c, err := m.d.Repo.Get(ctx, tx, channelID)
		if errors.Is(err, domain.ErrChannelNotFound) || (err == nil && !c.Active()) {
			return nil
		}
		if err != nil {
			return err
		}
		c.Revoke(m.d.Clock.Now())
		return m.d.Repo.Save(ctx, tx, c)
	})
}

// VerifiedChannels — подтверждённые каналы пользователя вида channel:
// куда, кроме адреса учётной записи, доставлять его оповещения (R0.8.6).
func (m *Manager) VerifiedChannels(ctx context.Context, tenantID, userID uuid.UUID, channel domain.Channel) ([]domain.ContactChannel, error) {
	var out []domain.ContactChannel
	err := m.d.Pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		all, err := m.d.Repo.ActiveOfUser(ctx, tx, userID, channel)
		for _, c := range all {
			if c.Status == domain.StatusVerified {
				out = append(out, c)
			}
		}
		return err
	})
	return out, err
}

// SyncMember заводит канал EMAIL участника userID по адресу его учётной
// записи (SyncAccountEmail); участника нет или он не активен — ничего не
// делает.
func (m *Manager) SyncMember(ctx context.Context, tenantID, userID uuid.UUID) error {
	email, ok, err := m.accountEmail(ctx, tenantID, userID)
	if err != nil || !ok {
		return err
	}
	_, err = m.SyncAccountEmail(ctx, tenantID, userID, email)
	return err
}

// SyncAccountEmail — канал EMAIL пользователя по адресу его учётной
// записи email: действующий канал с тем же адресом возвращается как
// есть; иначе прежние каналы EMAIL отзываются (адрес учётной записи
// изменился) и заводится новый, сразу подтверждённый. Повтор и
// одновременный вызов безопасны: второй находит канал первого.
func (m *Manager) SyncAccountEmail(ctx context.Context, tenantID, userID uuid.UUID, email string) (domain.ContactChannel, error) {
	address := domain.NormalizeEmail(email)
	mac := m.mac(tenantID, domain.ChannelEmail, address)
	if c, found, err := m.findActive(ctx, tenantID, userID, domain.ChannelEmail, mac); err != nil || found {
		return c, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return domain.ContactChannel{}, fmt.Errorf("notification: идентификатор канала: %w", err)
	}
	sealed, err := m.d.Keys.Seal(ctx, tenantID, []byte(address), addressAAD(id))
	if err != nil {
		return domain.ContactChannel{}, fmt.Errorf("notification: шифрование адреса: %w", err)
	}
	now := m.d.Clock.Now()
	c := domain.ContactChannel{
		ID: id, TenantID: tenantID, UserID: userID, Channel: domain.ChannelEmail,
		AddressCiphertext: sealed, AddressMAC: mac, MaskedAddress: domain.MaskEmail(address),
		Status: domain.StatusVerified, VerifiedAt: now,
	}
	var out domain.ContactChannel
	err = m.d.Pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		old, err := m.d.Repo.ActiveOfUser(ctx, tx, userID, domain.ChannelEmail)
		if err != nil {
			return err
		}
		for _, o := range old {
			if m.d.MAC.Equal(o.AddressMAC, mac) {
				out = o
				return nil
			}
			o.Revoke(now)
			if err := m.d.Repo.Save(ctx, tx, o); err != nil {
				return err
			}
		}
		if err := m.d.Repo.Insert(ctx, tx, c); err != nil {
			return err
		}
		out = c
		return nil
	})
	if errors.Is(err, domain.ErrChannelExists) {
		// Канал завёл одновременный вызов — он и есть результат.
		c, _, err := m.findActive(ctx, tenantID, userID, domain.ChannelEmail, mac)
		return c, err
	}
	return out, err
}

// RevokeUser отзывает все действующие каналы пользователя: участник
// исключён из организации (tenant.member.changed, REMOVED), и его
// адреса больше не нужны ни для доставки, ни для чего-либо ещё
// (минимизация персональных данных; 08, раздел 5.5); в той же
// транзакции удаляются его предпочтения оповещений (R1.6.4). Возвращает
// число отозванных.
func (m *Manager) RevokeUser(ctx context.Context, tenantID, userID uuid.UUID) (int, error) {
	n := 0
	err := m.d.Pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		now := m.d.Clock.Now()
		for after := uuid.Nil; ; {
			rows, err := m.d.Repo.ListActive(ctx, tx, userID, after, maxLimit)
			if err != nil {
				return err
			}
			for _, c := range rows {
				c.Revoke(now)
				if err := m.d.Repo.Save(ctx, tx, c); err != nil {
					return err
				}
				n++
			}
			if len(rows) < maxLimit {
				break
			}
			after = rows[len(rows)-1].ID
		}
		// Настройки исключённого больше не нужны («удаление его настроек»,
		// 06-data-contracts.md, раздел 3; R1.6.4).
		if m.d.Preferences != nil {
			return m.d.Preferences.DeleteOfUser(ctx, tx, userID)
		}
		return nil
	})
	return n, err
}

// PurgeUserData — port.Notifications (FR-48a, R1.5.5): каналы субъекта
// отзываются так же, как при исключении участника (RevokeUser); событие
// исключения делает то же, а шаг заявки субъекта подтверждает результат
// и тогда, когда событие ушло в очередь неразобранных.
func (m *Manager) PurgeUserData(ctx context.Context, req port.PurgeUserDataRequest) (port.PurgeUserDataResponse, error) {
	if req.TenantID == uuid.Nil || req.UserID == uuid.Nil {
		return port.PurgeUserDataResponse{}, apperr.New(apperr.Invalid, "notifications: не заданы организация и пользователь")
	}
	n, err := m.RevokeUser(ctx, req.TenantID, req.UserID)
	if err != nil {
		return port.PurgeUserDataResponse{}, fmt.Errorf("notifications: каналы субъекта: %w", err)
	}
	return port.PurgeUserDataResponse{RevokedChannels: int32(n)}, nil // #nosec G115 -- каналов пользователя — единицы
}

// accountEmail — адрес учётной записи активного участника userID;
// ok = false — участника нет или он не активен.
func (m *Manager) accountEmail(ctx context.Context, tenantID, userID uuid.UUID) (string, bool, error) {
	cursor := ""
	for {
		resp, err := m.d.Members.ListMembers(ctx, tenantport.ListMembersRequest{
			TenantID: tenantID, Cursor: cursor, Limit: membersPage})
		if err != nil {
			return "", false, err
		}
		for _, mb := range resp.Members {
			if mb.UserID == userID {
				return mb.Email, mb.Status == tenantport.MemberStatusActive && mb.Email != "", nil
			}
		}
		if resp.NextCursor == "" {
			return "", false, nil
		}
		cursor = resp.NextCursor
	}
}

// provider — способ доставки канала, добавляемого пользователем.
func (m *Manager) provider(channel domain.Channel, push domain.PushProvider) (Provider, error) {
	switch {
	case channel == domain.ChannelEmail:
		return nil, apperr.Explained(apperr.Invalid, errEmailNotAdded,
			"Адрес электронной почты учётной записи уже является каналом оповещений; другой адрес добавить нельзя.")
	case channel == domain.ChannelPush && push == "":
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/pushProvider",
			Detail: "Для канала push обязателен провайдер доставки.", Code: "required"})
	case channel != domain.ChannelPush && push != "":
		return nil, apperr.InvalidInput(apperr.Violation{Pointer: "/pushProvider",
			Detail: "Провайдер доставки задаётся только для канала push.", Code: "not-allowed"})
	}
	p, ok := m.d.Providers[ProviderKey{Channel: channel, Push: push}]
	if !ok {
		return nil, apperr.Explained(apperr.Invalid, fmt.Errorf("%w: %s %s", errNoProvider, channel, push),
			"Этот канал оповещений пока недоступен.")
	}
	return p, nil
}

// issueCode выпускает и отправляет код подтверждения канала c.
func (m *Manager) issueCode(ctx context.Context, p Provider, c domain.ContactChannel, normalized string) error {
	d, err := m.d.Attempts.Take(ctx, ratelimit.Key{Name: issueKey(c.ID), Limit: issueLimit})
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, err)
	}
	if !d.Allowed {
		return apperr.Limited(limitOf(d), errTooManyCodes)
	}
	code, err := newCode()
	if err != nil {
		return err
	}
	if err := m.d.Codes.Put(ctx, c.ID, m.codeMAC(c.ID, code), codeTTL); err != nil {
		return apperr.Wrap(apperr.Unavailable, err)
	}
	if err := p.SendCode(ctx, c, normalized, code); err != nil {
		return apperr.Explained(apperr.Unavailable, fmt.Errorf("%w: %w", errSendCode, err),
			"Не удалось отправить код подтверждения; повторите добавление канала.")
	}
	return nil
}

func (m *Manager) findActive(ctx context.Context, tenantID, userID uuid.UUID, channel domain.Channel, mac []byte) (domain.ContactChannel, bool, error) {
	var (
		c     domain.ContactChannel
		found bool
	)
	err := m.d.Pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		c, found, err = m.d.Repo.FindActive(ctx, tx, userID, channel, mac)
		return err
	})
	return c, found, err
}

// insert сохраняет новый канал; одновременное добавление того же адреса
// возвращает канал, сохранённый первым. Push-канал вставляется под
// разделяемой блокировкой настройки push организации после повторной
// проверки (R2.7.3): выключение, идущее одновременно, либо дождётся
// вставки и отзовёт и этот канал, либо закончится раньше, и вставка
// получит отказ.
func (m *Manager) insert(ctx context.Context, c domain.ContactChannel) (domain.ContactChannel, error) {
	err := m.d.Pool.InTenantTx(ctx, c.TenantID, func(tx pgx.Tx) error {
		if c.Channel == domain.ChannelPush && m.d.Policies != nil {
			if err := m.d.Policies.Lock(ctx, tx, c.TenantID, true); err != nil {
				return err
			}
			if err := m.pushAllowed(ctx, tx); err != nil {
				return err
			}
		}
		return m.d.Repo.Insert(ctx, tx, c)
	})
	if errors.Is(err, domain.ErrChannelExists) {
		existing, found, err := m.findActive(ctx, c.TenantID, c.UserID, c.Channel, c.AddressMAC)
		if err == nil && !found {
			err = domain.ErrChannelNotFound
		}
		return existing, err
	}
	return c, err
}

func (m *Manager) get(ctx context.Context, tenantID, userID, channelID uuid.UUID) (domain.ContactChannel, error) {
	var c domain.ContactChannel
	err := m.d.Pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		c, err = m.d.Repo.Lock(ctx, tx, channelID, userID)
		return err
	})
	return c, notFound(err)
}

// mac — имитовставка адреса для поиска дубликатов. Организация и канал —
// в сообщении: один адрес в двух организациях даёт разные значения, и
// копия таблицы не связывает между собой их пользователей. Фикстура двух
// организаций (testkit.TwoTenants) строит сообщение так же.
func (m *Manager) mac(tenantID uuid.UUID, channel domain.Channel, key string) []byte {
	return m.d.MAC.Sum([]byte("alveola.contact.v1|" + tenantID.String() + "|" + string(channel) + "|" + key))
}

// codeMAC — имитовставка кода подтверждения канала: код в Redis не
// хранится, а значение одного канала не подходит к другому.
func (m *Manager) codeMAC(channelID uuid.UUID, code string) []byte {
	return m.d.MAC.Sum([]byte("alveola.channel-code.v1|" + channelID.String() + "|" + code))
}

// addressAAD — связанные данные шифротекста адреса: канал. Шифротекст,
// перенесённый в другую строку, не расшифровывается.
func addressAAD(channelID uuid.UUID) []byte {
	return []byte("alveola.contact.v1|" + channelID.String())
}

func verifyKey(channelID uuid.UUID) string { return "channel-verify:" + channelID.String() }

func issueKey(channelID uuid.UUID) string { return "channel-code:" + channelID.String() }

// newCode — шестизначный код из криптографического генератора.
func newCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", fmt.Errorf("notification: код подтверждения: %w", err)
	}
	return fmt.Sprintf("%0*d", codeDigits, n.Int64()), nil
}

func limitOf(d ratelimit.Decision) apperr.RateLimit {
	return apperr.RateLimit{Limit: d.Limit, Remaining: d.Remaining, ResetAt: d.ResetAt, RetryAfter: d.RetryAfter}
}

// cursor — канал, после которого продолжается перечень (курсор —
// идентификатор последнего канала страницы); ok = false — курсор не
// разбирается.
func cursor(s string) (uuid.UUID, bool) {
	if s == "" {
		return uuid.Nil, true
	}
	id, err := uuid.Parse(s)
	return id, err == nil
}

// notFound — вид NotFound у доменной ошибки «канала нет».
func notFound(err error) error {
	if errors.Is(err, domain.ErrChannelNotFound) {
		return apperr.Wrap(apperr.NotFound, err)
	}
	return err
}

// info — канал в типах порта: без шифротекста и имитовставки.
func info(c domain.ContactChannel) port.ContactChannel {
	return port.ContactChannel{
		ChannelID: c.ID, TenantID: c.TenantID, UserID: c.UserID, Channel: c.Channel, MaskedAddress: c.MaskedAddress,
		VerificationStatus: c.Status, VerifiedAt: c.VerifiedAt, PushProvider: c.PushProvider,
		ConsentVersion: c.ConsentVersion, ConsentAt: c.ConsentAt,
	}
}
