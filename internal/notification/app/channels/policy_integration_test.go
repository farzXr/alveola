//go:build integration

package channels_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
)

func (e *env) addPush(t *testing.T, provider port.PushProvider, address string) (port.ContactChannel, error) {
	t.Helper()
	resp, err := e.pm.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
		Channel: port.ChannelPush, PushProvider: provider, Address: address,
		ConsentVersion: port.CrossBorderNoticeVersion})
	return resp.Channel, err
}

// GetPushConfig (R2.5.2): подключённые провайдеры, предупреждение о
// трансграничной передаче и разрешение владельца — ответ модуля, Gateway их
// больше не хранит; текст предупреждения владельцу приходит с настройкой.
func TestPushConfig_FromModule(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got, err := e.pm.GetPushConfig(t.Context(), port.GetPushConfigRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.NotEmpty(t, got.Providers)
	assert.Equal(t, port.CrossBorderNoticeVersion, got.CrossBorderNotice.Version)
	assert.Equal(t, port.CrossBorderNoticeText, got.CrossBorderNotice.Text)
	assert.False(t, got.OrganizationEnabled, "владелец не решал")

	set, err := e.pm.SetPushPolicy(t.Context(), port.SetPushPolicyRequest{TenantID: e.tenant, UserID: uuid.New(), Enabled: true,
		OwnerNoticeVersion: port.OwnerPushNoticeVersion})
	require.NoError(t, err)
	assert.Equal(t, port.OwnerPushNoticeVersion, set.Policy.OwnerNotice.Version)
	policy, err := e.pm.GetPushPolicy(t.Context(), port.GetPushPolicyRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.Equal(t, port.OwnerPushNoticeText, policy.Policy.OwnerNotice.Text)
	got, err = e.pm.GetPushConfig(t.Context(), port.GetPushConfigRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.True(t, got.OrganizationEnabled)
}

// EN-R2.7c, US-606 (08, раздел 5.7, мера 3; R2.7.3): пока владелец не
// включил push, первая подписка в организации отклоняется (409 с
// пояснением); включение требует версии предупреждения владельцу
// (422 /ownerNoticeVersion без неё), после включения токен RuStore
// регистрируется и подтверждается кодом из сообщения push. Выключение
// отзывает все push-каналы организации (шифротекст стирается) и снова
// запрещает подписку; повтор выключения ничего не меняет.
func TestPushPolicy_OwnerSwitch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	owner := uuid.New()

	got, err := e.pm.GetPushPolicy(t.Context(), port.GetPushPolicyRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.False(t, got.Policy.Enabled)
	assert.False(t, got.Policy.Decided)

	_, err = e.addPush(t, port.PushRuStore, "push:rustore-token-1")
	require.True(t, apperr.Is(err, apperr.Conflict), "push не включён владельцем: %v", err)
	assert.Contains(t, apperr.DetailOf(err), "владелец организации")

	_, err = e.pm.SetPushPolicy(t.Context(), port.SetPushPolicyRequest{TenantID: e.tenant, UserID: owner, Enabled: true})
	require.True(t, apperr.Is(err, apperr.Invalid), "без версии предупреждения: %v", err)

	set, err := e.pm.SetPushPolicy(t.Context(), port.SetPushPolicyRequest{TenantID: e.tenant, UserID: owner, Enabled: true,
		OwnerNoticeVersion: port.OwnerPushNoticeVersion})
	require.NoError(t, err)
	assert.True(t, set.Policy.Enabled)
	assert.True(t, set.Policy.Decided)
	assert.Equal(t, owner, set.Policy.ChangedBy)
	assert.Equal(t, port.OwnerPushNoticeVersion, set.Policy.AcceptedNoticeVersion)
	again, err := e.pm.SetPushPolicy(t.Context(), port.SetPushPolicyRequest{TenantID: e.tenant, UserID: uuid.New(),
		Enabled: true, OwnerNoticeVersion: port.OwnerPushNoticeVersion})
	require.NoError(t, err)
	assert.Equal(t, owner, again.Policy.ChangedBy, "повтор того же значения не меняет автора")

	rustore, err := e.addPush(t, port.PushRuStore, "push:rustore-token-1")
	require.NoError(t, err)
	assert.Equal(t, port.PushRuStore, rustore.PushProvider)
	_, err = e.pm.VerifyContactChannel(t.Context(), port.VerifyContactChannelRequest{ChannelID: rustore.ChannelID,
		TenantID: e.tenant, UserID: e.user, VerificationCode: e.push.last(rustore.ChannelID)})
	require.NoError(t, err)
	web, err := e.addPush(t, port.PushWebPush, "push:browser-1")
	require.NoError(t, err)

	off, err := e.pm.SetPushPolicy(t.Context(), port.SetPushPolicyRequest{TenantID: e.tenant, UserID: owner})
	require.NoError(t, err)
	assert.False(t, off.Policy.Enabled)
	assert.Equal(t, int32(2), off.RevokedChannels, "подтверждённый и неподтверждённый каналы отозваны")
	assert.Equal(t, port.OwnerPushNoticeVersion, off.Policy.AcceptedNoticeVersion, "принятая версия сохраняется")
	for _, id := range []uuid.UUID{rustore.ChannelID, web.ChannelID} {
		r := e.raw(t, id)
		assert.Equal(t, "REVOKED", r.status)
		assert.Empty(t, r.ciphertext, "шифротекст токена стёрт")
	}
	for _, c := range e.list(t) {
		assert.NotEqual(t, port.ChannelPush, c.Channel, "push-каналов в перечне нет")
	}
	_, err = e.addPush(t, port.PushRuStore, "push:rustore-token-2")
	require.True(t, apperr.Is(err, apperr.Conflict), "push выключен: %v", err)
	assert.Contains(t, apperr.DetailOf(err), "выключил")

	repeat, err := e.pm.SetPushPolicy(t.Context(), port.SetPushPolicyRequest{TenantID: e.tenant, UserID: owner})
	require.NoError(t, err)
	assert.Zero(t, repeat.RevokedChannels)
}

// EN-R2.7c: неподтверждённая подписка до выключателя — не оформленная
// подписка: первую подписку в организации она не открывает, пока
// владелец не решил, а подтверждённая открывает.
func TestPushPolicy_UnverifiedDoesNotOpenFirstSubscription(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	pending, err := e.m.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
		Channel: port.ChannelPush, PushProvider: port.PushWebPush, Address: "push:legacy",
		ConsentVersion: port.CrossBorderNoticeVersion})
	require.NoError(t, err)

	got, err := e.pm.GetPushPolicy(t.Context(), port.GetPushPolicyRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.False(t, got.Policy.Enabled, "неподтверждённая подписка не разрешает push")
	_, err = e.addPush(t, port.PushRuStore, "push:rustore-token-7")
	require.True(t, apperr.Is(err, apperr.Conflict), "push не включён владельцем: %v", err)

	_, err = e.pm.VerifyContactChannel(t.Context(), port.VerifyContactChannelRequest{ChannelID: pending.Channel.ChannelID,
		TenantID: e.tenant, UserID: e.user, VerificationCode: e.push.last(pending.Channel.ChannelID)})
	require.NoError(t, err)
	got, err = e.pm.GetPushPolicy(t.Context(), port.GetPushPolicyRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.True(t, got.Policy.Enabled, "подтверждённая подписка до выключателя продолжает работать")
	_, err = e.addPush(t, port.PushRuStore, "push:rustore-token-7")
	require.NoError(t, err)
}

// EN-R2.7c: подписки, оформленные до появления выключателя (R0.8.6),
// продолжают работать — настройки нет, но в организации есть
// подтверждённый push-канал: push разрешён, и пользователь добавляет ещё
// один канал. Настройка одной организации не видна другой (RLS).
func TestPushPolicy_GrandfatheredAndIsolated(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// Подписка до выключателя — через менеджер без настройки.
	legacy, err := e.m.AddContactChannel(t.Context(), port.AddContactChannelRequest{TenantID: e.tenant, UserID: e.user,
		Channel: port.ChannelPush, PushProvider: port.PushWebPush, Address: "push:legacy",
		ConsentVersion: port.CrossBorderNoticeVersion})
	require.NoError(t, err)
	_, err = e.m.VerifyContactChannel(t.Context(), port.VerifyContactChannelRequest{ChannelID: legacy.Channel.ChannelID,
		TenantID: e.tenant, UserID: e.user, VerificationCode: e.push.last(legacy.Channel.ChannelID)})
	require.NoError(t, err)
	got, err := e.pm.GetPushPolicy(t.Context(), port.GetPushPolicyRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.True(t, got.Policy.Enabled)
	assert.False(t, got.Policy.Decided)
	_, err = e.addPush(t, port.PushRuStore, "push:rustore-token-9")
	require.NoError(t, err)

	other := uuid.New()
	_, err = e.pm.SetPushPolicy(t.Context(), port.SetPushPolicyRequest{TenantID: other, UserID: uuid.New()})
	require.NoError(t, err)
	got, err = e.pm.GetPushPolicy(t.Context(), port.GetPushPolicyRequest{TenantID: e.tenant})
	require.NoError(t, err)
	assert.False(t, got.Policy.Decided, "выключение в другой организации эту не трогает")
	var n int
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `SELECT count(*) FROM notifications.push_policies`).Scan(&n)
	}))
	assert.Zero(t, n, "строка другой организации под RLS не видна")
	assert.Len(t, e.list(t), 3, "свои каналы не отозваны: почта и два push")
}
