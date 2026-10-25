//go:build integration

package channels_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/cache"
	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/channels"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/pgkeys"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// fakeProvider — способ доставки канала для тестов: адрес «push:<ключ>»,
// ключ поиска дубликатов — до «#», отправленные коды запоминаются.
type fakeProvider struct {
	mu    sync.Mutex
	codes map[uuid.UUID][]string
}

func (p *fakeProvider) Normalize(address string) (string, error) {
	a := strings.TrimSpace(address)
	if !strings.HasPrefix(a, "push:") {
		return "", errors.New("адрес подписки не разбирается")
	}
	return a, nil
}

func (p *fakeProvider) DedupKey(normalized string) string {
	k, _, _ := strings.Cut(normalized, "#")
	return k
}

func (p *fakeProvider) Mask(normalized string) string {
	return "push/…" + normalized[len(normalized)-4:]
}

func (p *fakeProvider) SendCode(_ context.Context, c domain.ContactChannel, _ string, code string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.codes[c.ID] = append(p.codes[c.ID], code)
	return nil
}

func (p *fakeProvider) last(id uuid.UUID) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.codes[id]
	if len(c) == 0 {
		return ""
	}
	return c[len(c)-1]
}

type env struct {
	m *channels.Manager
	// pm — тот же менеджер с настройкой push организации (R2.7.3) и
	// провайдером RuStore Push.
	pm       *channels.Manager
	pool     *pg.Pool
	db       testkit.PostgresDB
	keys     *crypto.TenantKeys
	push     *fakeProvider
	tenant   uuid.UUID
	user     uuid.UUID
	email    string
	members  *tenantmocks.Tenant
	adminSQL func(q string, args ...any) pgx.Row
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 8})
	require.NoError(t, err)
	t.Cleanup(closePool)
	rdb := redis.NewClient(testkit.Redis(t).Options())
	t.Cleanup(func() { assert.NoError(t, rdb.Close()) })
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, pgkeys.New(pool))
	require.NoError(t, err)
	mac, err := crypto.NewMAC(testkit.TestHMACKey)
	require.NoError(t, err)
	e := &env{pool: pool, db: db, keys: keys, push: &fakeProvider{codes: map[uuid.UUID][]string{}},
		tenant: uuid.New(), user: uuid.New(), email: "Owner@Example.test", members: tenantmocks.NewTenant(t)}
	e.members.EXPECT().ListMembers(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req tenantport.ListMembersRequest) (tenantport.ListMembersResponse, error) {
			return tenantport.ListMembersResponse{Members: []tenantport.MembershipInfo{
				{TenantID: req.TenantID, UserID: uuid.New(), Email: "other@example.test", Status: tenantport.MemberStatusActive},
				{TenantID: req.TenantID, UserID: e.user, Email: e.email, Status: tenantport.MemberStatusActive},
			}}, nil
		}).Maybe()
	clk := clock.System{}
	deps := channels.Deps{
		Pool: pool, Repo: repo.NewChannels(), Keys: keys, MAC: mac, Codes: cache.NewCodes(rdb),
		Attempts: ratelimit.New(rdb, clk), Members: e.members, Clock: clk,
		Providers: map[channels.ProviderKey]channels.Provider{{Channel: domain.ChannelPush, Push: domain.PushWebPush}: e.push},
	}
	e.m = channels.New(deps)
	deps.Policies = repo.NewPolicies()
	deps.Providers = map[channels.ProviderKey]channels.Provider{
		{Channel: domain.ChannelPush, Push: domain.PushWebPush}: e.push,
		{Channel: domain.ChannelPush, Push: domain.PushRuStore}: e.push,
	}
	e.pm = channels.New(deps)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	e.adminSQL = func(q string, args ...any) pgx.Row { return admin.QueryRow(t.Context(), q, args...) }
	return e
}

// raw — строка канала, прочитанная из базы напрямую суперпользователем
// (US-611: «When запись прочитана напрямую из базы»).
type raw struct {
	ciphertext, mac []byte
	masked, status  string
}

func (e *env) raw(t *testing.T, id uuid.UUID) raw {
	t.Helper()
	var r raw
	require.NoError(t, e.adminSQL(`SELECT address_ciphertext, address_hmac, address_masked, verification_status
		FROM notifications.contact_channels WHERE channel_id = $1`, id).Scan(&r.ciphertext, &r.mac, &r.masked, &r.status))
	return r
}

func (e *env) list(t *testing.T) []port.ContactChannel {
	t.Helper()
	resp, err := e.m.ListContactChannels(t.Context(), port.ListContactChannelsRequest{TenantID: e.tenant, UserID: e.user})
	require.NoError(t, err)
	return resp.Channels
}

// US-611, FR-28c: адрес учётной записи — канал EMAIL, заведённый модулем
// при первом обращении к перечню, подтверждённый. В базе адрес только
// шифротекстом ключом организации (формат 2, открытого текста нет),
// маской и имитовставкой с секретным ключом: она не равна простому хешу
// адреса и различается у одного адреса в двух организациях. Расшифровать
// адрес можно только ключом организации.
func TestChannels_US611_AccountEmailEncrypted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got := e.list(t)
	require.Len(t, got, 1)
	ch := got[0]
	assert.Equal(t, port.ChannelEmail, ch.Channel)
	assert.Equal(t, port.VerificationVerified, ch.VerificationStatus)
	assert.Equal(t, "o***@example.test", ch.MaskedAddress)
	assert.False(t, ch.VerifiedAt.IsZero())

	r := e.raw(t, ch.ChannelID)
	assert.Equal(t, byte(2), r.ciphertext[0], "шифротекст ключом организации")
	assert.NotContains(t, strings.ToLower(string(r.ciphertext)), "owner@example.test", "адреса в открытом виде нет")
	assert.Equal(t, "o***@example.test", r.masked)
	assert.Len(t, r.mac, 32)
	plainHash := sha256.Sum256([]byte("owner@example.test"))
	assert.NotEqual(t, plainHash[:], r.mac, "имитовставка с ключом, а не простой хеш")

	plain, err := e.keys.Open(t.Context(), e.tenant, r.ciphertext, []byte("alveola.contact.v1|"+ch.ChannelID.String()))
	require.NoError(t, err)
	assert.Equal(t, "owner@example.test", string(plain), "адрес — в каноническом виде")
	_, err = e.keys.Open(t.Context(), uuid.New(), r.ciphertext, []byte("alveola.contact.v1|"+ch.ChannelID.String()))
	require.Error(t, err, "ключом другой организации не расшифровывается")

	other, err := e.m.SyncAccountEmail(t.Context(), uuid.New(), uuid.New(), "owner@example.test")
	require.NoError(t, err)
	assert.NotEqual(t, r.mac, e.raw(t, other.ID).mac, "тот же адрес в другой организации — другая имитовставка")

	again := e.list(t)
	require.Len(t, again, 1)
	assert.Equal(t, ch.ChannelID, again[0].ChannelID, "повтор не заводит второй канал")
}

// Адрес учётной записи изменился: прежний канал EMAIL отзывается (его
// шифротекст стирается), новый заводится; повтор с тем же адресом
// возвращает тот же канал.
func TestChannels_AccountEmailChanged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	first, err := e.m.SyncAccountEmail(t.Context(), e.tenant, e.user, "first@example.test")
	require.NoError(t, err)
	same, err := e.m.SyncAccountEmail(t.Context(), e.tenant, e.user, " FIRST@example.test ")
	require.NoError(t, err)
	assert.Equal(t, first.ID, same.ID)

	second, err := e.m.SyncAccountEmail(t.Context(), e.tenant, e.user, "second@example.test")
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, second.ID)
	old := e.raw(t, first.ID)
	assert.Equal(t, "REVOKED", old.status)
	assert.Empty(t, old.ciphertext, "шифротекст отозванного стёрт")
	assert.Equal(t, "f***@example.test", old.masked, "маска остаётся для журнала доставки")
}

// FR-28a: канал, добавленный пользователем, — PENDING с кодом,
// отправленным по самому каналу; повтор того же адреса — тот же канал и
// новый код (прежний недействителен); неверный код — 422 с указателем
// /code; верный — VERIFIED; удаление — отзыв со стиранием шифротекста;
// адрес учётной записи не удаляется (409).
func TestChannels_AddVerifyRemove(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	add := func(address string) port.ContactChannel {
		resp, err := e.m.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
			Channel: port.ChannelPush, PushProvider: port.PushWebPush, ConsentVersion: port.CrossBorderNoticeVersion, Address: address})
		require.NoError(t, err)
		return resp.Channel
	}
	ch := add("push:endpoint-1#keys-a")
	assert.Equal(t, port.VerificationPending, ch.VerificationStatus)
	assert.Equal(t, "push/…ys-a", ch.MaskedAddress)
	firstCode := e.push.last(ch.ChannelID)
	require.Len(t, firstCode, 6)

	dup := add("push:endpoint-1#keys-b")
	assert.Equal(t, ch.ChannelID, dup.ChannelID, "дубликат — по адресу службы, а не по ключам")
	code := e.push.last(ch.ChannelID)
	verify := func(code string) (port.ContactChannel, error) {
		resp, err := e.m.VerifyContactChannel(t.Context(), port.VerifyContactChannelRequest{
			ChannelID: ch.ChannelID, TenantID: e.tenant, UserID: e.user, VerificationCode: code})
		return resp.Channel, err
	}
	if firstCode != code {
		_, err := verify(firstCode)
		require.True(t, apperr.Is(err, apperr.Invalid), "прежний код недействителен: %v", err)
	}
	_, err := verify("000000x")
	require.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	assert.Equal(t, "/code", apperr.ViolationsOf(err)[0].Pointer)
	verified, err := verify(code)
	require.NoError(t, err)
	assert.Equal(t, port.VerificationVerified, verified.VerificationStatus)
	again, err := verify("любой")
	require.NoError(t, err, "подтверждённый — как есть")
	assert.Equal(t, port.VerificationVerified, again.VerificationStatus)

	require.Len(t, e.list(t), 2, "адрес учётной записи и push")
	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: ch.ChannelID,
		TenantID: e.tenant, UserID: e.user})
	require.NoError(t, err)
	r := e.raw(t, ch.ChannelID)
	assert.Equal(t, "REVOKED", r.status)
	assert.Empty(t, r.ciphertext)
	left := e.list(t)
	require.Len(t, left, 1)
	assert.Equal(t, port.ChannelEmail, left[0].Channel)

	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: ch.ChannelID,
		TenantID: e.tenant, UserID: e.user})
	require.True(t, apperr.Is(err, apperr.NotFound), "удалённый повторно не удаляется: %v", err)
	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: left[0].ChannelID,
		TenantID: e.tenant, UserID: e.user})
	require.True(t, apperr.Is(err, apperr.Conflict), "%v", err)
	assert.Contains(t, apperr.DetailOf(err), "гарантированный канал")

	readded := add("push:endpoint-1#keys-c")
	assert.NotEqual(t, ch.ChannelID, readded.ChannelID, "адрес отозванного канала добавляется снова")
}

// 10d/13, Verifier: не более пяти попыток ввода кода — шестая отклоняется
// ограничением частоты даже с верным кодом.
func TestChannels_VerifyAttemptsLimited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	resp, err := e.m.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
		Channel: port.ChannelPush, PushProvider: port.PushWebPush, ConsentVersion: port.CrossBorderNoticeVersion, Address: "push:endpoint-2"})
	require.NoError(t, err)
	id := resp.Channel.ChannelID
	req := port.VerifyContactChannelRequest{ChannelID: id, TenantID: e.tenant, UserID: e.user, VerificationCode: "wrong"}
	for range 5 {
		_, err := e.m.VerifyContactChannel(t.Context(), req)
		require.True(t, apperr.Is(err, apperr.Invalid), "%v", err)
	}
	req.VerificationCode = e.push.last(id)
	_, err = e.m.VerifyContactChannel(t.Context(), req)
	require.True(t, apperr.Is(err, apperr.RateLimited), "%v", err)
	rl, ok := apperr.RateLimitOf(err)
	require.True(t, ok)
	assert.Equal(t, 5, rl.Limit)
	assert.Positive(t, rl.RetryAfter)
}

// Свои каналы (self): канал другого пользователя той же организации
// не подтверждается и не удаляется — 404, как несуществующий; в его
// перечень чужие каналы не попадают.
func TestChannels_OtherUsersChannelNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	resp, err := e.m.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
		Channel: port.ChannelPush, PushProvider: port.PushWebPush, ConsentVersion: port.CrossBorderNoticeVersion, Address: "push:endpoint-3"})
	require.NoError(t, err)
	stranger := uuid.New()
	_, err = e.m.VerifyContactChannel(t.Context(), port.VerifyContactChannelRequest{ChannelID: resp.Channel.ChannelID,
		TenantID: e.tenant, UserID: stranger, VerificationCode: e.push.last(resp.Channel.ChannelID)})
	require.True(t, apperr.Is(err, apperr.NotFound), "%v", err)
	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: resp.Channel.ChannelID,
		TenantID: e.tenant, UserID: stranger})
	require.True(t, apperr.Is(err, apperr.NotFound), "%v", err)
	list, err := e.m.ListContactChannels(t.Context(), port.ListContactChannelsRequest{TenantID: e.tenant, UserID: stranger})
	require.NoError(t, err)
	assert.Empty(t, list.Channels, "участника нет — ни своих каналов, ни чужих")
	assert.Equal(t, "PENDING", e.raw(t, resp.Channel.ChannelID).status, "канал не тронут")
}

// Отказы добавления: адрес учётной записи (EMAIL) через API не
// добавляется; канал без подключённого провайдера (SMS, push APNs) —
// 422 с пояснением; провайдер push обязателен и только у push (FR-27a);
// неверный адрес — указатель /address.
func TestChannels_AddRejected(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, c := range []struct {
		name    string
		req     port.AddContactChannelRequest
		pointer string
	}{
		{"email", port.AddContactChannelRequest{Channel: port.ChannelEmail, Address: "x@example.test"}, ""},
		{"sms", port.AddContactChannelRequest{Channel: port.ChannelSMS, Address: "+79990000000"}, ""},
		{"push без провайдера", port.AddContactChannelRequest{Channel: port.ChannelPush, Address: "push:x"}, "/pushProvider"},
		{"sms с провайдером", port.AddContactChannelRequest{Channel: port.ChannelSMS, PushProvider: port.PushFCM,
			Address: "+79990000000"}, "/pushProvider"},
		{"apns не подключён", port.AddContactChannelRequest{Channel: port.ChannelPush, PushProvider: port.PushAPNS,
			Address: "push:x"}, ""},
		{"неверный адрес", port.AddContactChannelRequest{Channel: port.ChannelPush, PushProvider: port.PushWebPush, ConsentVersion: port.CrossBorderNoticeVersion,
			Address: "mailto:x"}, "/address"},
	} {
		c.req.TenantID, c.req.UserID = e.tenant, e.user
		_, err := e.m.AddContactChannel(t.Context(), c.req)
		require.True(t, apperr.Is(err, apperr.Invalid), "%s: %v", c.name, err)
		if c.pointer != "" {
			require.NotEmpty(t, apperr.ViolationsOf(err), c.name)
			assert.Equal(t, c.pointer, apperr.ViolationsOf(err)[0].Pointer, c.name)
		} else {
			assert.NotEmpty(t, apperr.DetailOf(err), "%s: пояснение", c.name)
		}
	}
	var n int
	require.NoError(t, e.adminSQL(`SELECT count(*) FROM notifications.contact_channels WHERE tenant_id = $1`, e.tenant).Scan(&n))
	assert.Zero(t, n, "отклонённое не сохранено")
}

// Исключённый участник (tenant.member.changed, REMOVED): все его каналы
// отозваны, шифротексты стёрты.
func TestChannels_RevokeUser(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	email, err := e.m.SyncAccountEmail(t.Context(), e.tenant, e.user, "gone@example.test")
	require.NoError(t, err)
	push, err := e.m.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
		Channel: port.ChannelPush, PushProvider: port.PushWebPush, ConsentVersion: port.CrossBorderNoticeVersion, Address: "push:endpoint-4"})
	require.NoError(t, err)

	n, err := e.m.RevokeUser(t.Context(), e.tenant, e.user)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	for _, id := range []uuid.UUID{email.ID, push.Channel.ChannelID} {
		r := e.raw(t, id)
		assert.Equal(t, "REVOKED", r.status)
		assert.Empty(t, r.ciphertext)
	}
	n, err = e.m.RevokeUser(t.Context(), e.tenant, e.user)
	require.NoError(t, err)
	assert.Zero(t, n, "повтор события ничего не меняет")
}

// addVerified добавляет пользователю канал push с адресом address и
// подтверждает его кодом из сообщения.
func (e *env) addVerified(t *testing.T, address string) port.ContactChannel {
	t.Helper()
	resp, err := e.m.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
		Channel: port.ChannelPush, PushProvider: port.PushWebPush, ConsentVersion: port.CrossBorderNoticeVersion, Address: address})
	require.NoError(t, err)
	v, err := e.m.VerifyContactChannel(t.Context(), port.VerifyContactChannelRequest{ChannelID: resp.Channel.ChannelID,
		TenantID: e.tenant, UserID: e.user, VerificationCode: e.push.last(resp.Channel.ChannelID)})
	require.NoError(t, err)
	return v.Channel
}

// US-610, FR-28b: «Given у меня два канала, When я удаляю один, Then
// операция выполнена; When я удаляю последний подтверждённый канал
// доставки критических оповещений, Then операция отклонена». Адрес
// учётной записи — гарантированный канал (Р-6), поэтому подтверждённый
// push рядом с ним удаляется всегда. Последним каналом критических
// оповещений push становится, когда адреса учётной записи среди
// действующих нет (здесь он отозван напрямую): удаление второго из двух
// push разрешено, последнего — 409 с пояснением, канал не тронут;
// неподтверждённый удаляется и тогда.
func TestChannels_US610_LastCriticalChannelGuarded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	email, err := e.m.SyncAccountEmail(t.Context(), e.tenant, e.user, e.email)
	require.NoError(t, err)
	first := e.addVerified(t, "push:endpoint-1#k")
	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: first.ChannelID,
		TenantID: e.tenant, UserID: e.user})
	require.NoError(t, err, "два канала — один удаляется")
	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: email.ID,
		TenantID: e.tenant, UserID: e.user})
	require.True(t, apperr.Is(err, apperr.Conflict), "%v", err)
	assert.Contains(t, apperr.DetailOf(err), "гарантированный канал")

	var revoked int
	require.NoError(t, e.adminSQL(`
		UPDATE notifications.contact_channels SET verification_status = 'REVOKED', revoked_at = now(), address_ciphertext = ''
		WHERE channel_id = $1 RETURNING 1`, email.ID).Scan(&revoked))
	second := e.addVerified(t, "push:endpoint-2#k")
	third := e.addVerified(t, "push:endpoint-3#k")
	pendingResp, err := e.m.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
		Channel: port.ChannelPush, PushProvider: port.PushWebPush, ConsentVersion: port.CrossBorderNoticeVersion,
		Address: "push:endpoint-4#k"})
	require.NoError(t, err)
	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: second.ChannelID,
		TenantID: e.tenant, UserID: e.user})
	require.NoError(t, err, "остаётся подтверждённый третий")
	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: third.ChannelID,
		TenantID: e.tenant, UserID: e.user})
	require.True(t, apperr.Is(err, apperr.Conflict), "последний подтверждённый канал критических оповещений: %v", err)
	assert.Contains(t, apperr.DetailOf(err), "последний подтверждённый канал")
	assert.Equal(t, "VERIFIED", e.raw(t, third.ChannelID).status, "канал не тронут")
	_, err = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: pendingResp.Channel.ChannelID,
		TenantID: e.tenant, UserID: e.user})
	require.NoError(t, err, "неподтверждённый удаляется всегда")
}

// FR-28b под конкуренцией: два одновременных удаления двух последних
// подтверждённых каналов — ровно одно выполняется, второе отклоняется:
// решение принимается над набором каналов под блокировкой.
func TestChannels_LastCriticalChannelConcurrentRemoval(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.addVerified(t, "push:endpoint-a#k")
	b := e.addVerified(t, "push:endpoint-b#k")
	var none int
	require.NoError(t, e.adminSQL(`SELECT count(*) FROM notifications.contact_channels WHERE user_id = $1 AND channel = 'EMAIL'`,
		e.user).Scan(&none))
	require.Zero(t, none, "адреса учётной записи нет: перечень не запрашивался")

	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, id := range []uuid.UUID{a.ChannelID, b.ChannelID} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.m.RemoveContactChannel(t.Context(), port.RemoveContactChannelRequest{ChannelID: id,
				TenantID: e.tenant, UserID: e.user})
		}()
	}
	wg.Wait()
	ok, conflict := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case apperr.Is(err, apperr.Conflict):
			conflict++
		default:
			t.Fatalf("неожиданная ошибка: %v", err)
		}
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, 1, conflict)
}
