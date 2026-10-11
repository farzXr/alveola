package domain_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/tenant/domain"
)

// Приглашение: адрес в нижнем регистре, роль по умолчанию — VIEWER
// (10e/08, defaultRole), срок — неделя, неизвестная роль и неверный адрес
// отвергаются.
func TestNewInvitation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 9, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	id, tenant, by := uuid.New(), uuid.New(), uuid.New()

	inv, err := domain.NewInvitation(id, tenant, " Admin@Example.Test ", "", by, "hash", now)
	require.NoError(t, err)
	assert.Equal(t, "admin@example.test", inv.Email)
	assert.Equal(t, domain.RoleViewer, inv.Role, "роль не указана — наименее привилегированная")
	assert.Equal(t, domain.InvitationPending, inv.Status)
	assert.Equal(t, now.UTC().Add(7*24*time.Hour), inv.ExpiresAt)
	assert.Equal(t, time.UTC, inv.ExpiresAt.Location())

	_, err = domain.NewInvitation(id, tenant, "a@example.test", "GOD", by, "hash", now)
	require.ErrorIs(t, err, domain.ErrInvalidRole)
	_, err = domain.NewInvitation(id, tenant, "Иван <a@example.test>", domain.RoleAdmin, by, "hash", now)
	require.ErrorIs(t, err, domain.ErrInvalidEmail)
}

// Состояние на момент чтения: действующее приглашение с истёкшим сроком
// — истёкшее и принять его нельзя; принятое и отозванное — как есть.
func TestInvitation_EffectiveStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	inv, err := domain.NewInvitation(uuid.New(), uuid.New(), "a@example.test", domain.RoleAdmin, uuid.New(), "h", now)
	require.NoError(t, err)
	assert.True(t, inv.Acceptable(now))
	assert.True(t, inv.Acceptable(inv.ExpiresAt.Add(-time.Nanosecond)))
	assert.False(t, inv.Acceptable(inv.ExpiresAt), "срок — до ExpiresAt не включительно")
	assert.Equal(t, domain.InvitationExpired, inv.EffectiveStatus(inv.ExpiresAt))

	inv.Status = domain.InvitationRevoked
	assert.Equal(t, domain.InvitationRevoked, inv.EffectiveStatus(now))
	assert.False(t, inv.Acceptable(now))
}

// Токен: 256 бит случайности в base64url (43 символа — не короче 32 по
// контракту), хеш — SHA-256 в шестнадцатеричной записи; хеш не зависит от
// пробелов вокруг токена.
func TestNewInvitationToken(t *testing.T) {
	t.Parallel()
	token, hash, err := domain.NewInvitationToken(bytes.NewReader(bytes.Repeat([]byte{0xAB}, 32)))
	require.NoError(t, err)
	assert.Len(t, token, 43)
	assert.Equal(t, "q6urq6urq6urq6urq6urq6urq6urq6urq6urq6urq6s", token)
	sum := sha256.Sum256([]byte(token))
	assert.Equal(t, hex.EncodeToString(sum[:]), hash)
	assert.Equal(t, hash, domain.HashInvitationToken(" "+token+"\n"))

	_, _, err = domain.NewInvitationToken(bytes.NewReader([]byte{1, 2, 3}))
	require.Error(t, err, "короткий источник случайности — отказ, а не короткий токен")

	a, _, err := domain.NewInvitationToken(nil)
	require.NoError(t, err)
	b, _, err := domain.NewInvitationToken(nil)
	require.NoError(t, err)
	assert.NotEqual(t, a, b)
}

// Роль OWNER назначает и отзывает только владелец: администратор
// приглашает и меняет роли остальных, но не делает владельцем ни себя,
// ни другого и не трогает владельцев.
func TestCanGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		actor, current, role domain.OrgRole
		ok                   bool
	}{
		{domain.RoleOwner, "", domain.RoleOwner, true},
		{domain.RoleOwner, domain.RoleOwner, domain.RoleAdmin, true},
		{domain.RoleAdmin, "", domain.RoleAdmin, true},
		{domain.RoleAdmin, domain.RoleViewer, domain.RoleOperator, true},
		{domain.RoleAdmin, "", domain.RoleOwner, false},
		{domain.RoleAdmin, domain.RoleAdmin, domain.RoleOwner, false},
		{domain.RoleAdmin, domain.RoleOwner, domain.RoleViewer, false},
	} {
		err := domain.CanGrant(tc.actor, tc.current, tc.role)
		if tc.ok {
			assert.NoError(t, err, "%+v", tc)
		} else {
			assert.ErrorIs(t, err, domain.ErrOwnerRoleRequiresOwner, "%+v", tc)
		}
	}
}

// Роль разбирается без учёта регистра; неизвестная — ошибка.
func TestParseOrgRole(t *testing.T) {
	t.Parallel()
	r, err := domain.ParseOrgRole(" admin ")
	require.NoError(t, err)
	assert.Equal(t, domain.RoleAdmin, r)
	_, err = domain.ParseOrgRole("superuser")
	require.ErrorIs(t, err, domain.ErrInvalidRole)
	assert.False(t, domain.OrgRole("").Valid())
}

// Участник по приглашению: роль — из приглашения, адрес — проверенный
// адрес учётной записи (R0.10.8: адрес приглашения хранится только
// шифротекстом), субъект — идентификатор пользователя, активен с момента
// принятия.
func TestNewInvitedMember(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 3, 9, 0, 0, 0, time.UTC)
	inv, err := domain.NewInvitation(uuid.New(), uuid.New(), "a@example.test", domain.RoleAdmin, uuid.New(), "h", now)
	require.NoError(t, err)
	user := uuid.New()
	m := domain.NewInvitedMember(inv, user, "a@example.test", " Пётр ", now.Add(time.Hour))
	assert.Equal(t, domain.Member{
		TenantID: inv.TenantID, UserID: user, IdPSubjectID: user.String(), Email: "a@example.test",
		DisplayName: "Пётр", Role: domain.RoleAdmin, Status: domain.MemberActive, JoinedAt: now.Add(time.Hour),
	}, m)
}
