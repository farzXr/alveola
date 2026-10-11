//go:build integration

package system_test

import (
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/email"
	"alveola/internal/notification/adapter/repo"
	"alveola/internal/notification/app/system"
	"alveola/internal/notification/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Письмо-приглашение (FR-7, R0.4.7) доходит до релея со ссылкой на экран
// приёма приглашения; журнал доставки — одна запись системного
// уведомления (без тревоги и пользователя, адрес по маске) с delivery_id
// = request_id. Повтор того же запроса (повторная доставка события)
// второго письма не даёт.
func TestSendSystem_InvitationOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mp := testkit.Mailpit(t)
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	clk := clock.System{}
	relay, err := email.NewSMTPRelay(config.SMTP{Addr: mp.SMTPAddr, From: "noreply@alveola.local", TLS: "none"}, clk)
	require.NoError(t, err)
	tmpl, err := email.ParseTemplates()
	require.NoError(t, err)
	svc := system.New(pool, repo.New(),
		email.New(relay, tmpl, email.Config{From: "noreply@alveola.local", BaseURL: "http://localhost:5173"}),
		clk, slog.New(slog.DiscardHandler))

	to := "invitee-" + uuid.NewString()[:8] + "@example.com"
	n := domain.SystemNotification{
		RequestID: uuid.New(), TenantID: uuid.New(), Template: domain.TemplateInvitation, Channel: domain.ChannelEmail,
		Address: to, OrganizationName: "Гимназия № 1", Role: "VIEWER",
		ExpiresAt: time.Now().Add(7 * 24 * time.Hour), Secret: "secret-token-value",
	}
	require.NoError(t, svc.SendSystem(ctx, n))
	require.NoError(t, svc.SendSystem(ctx, n), "повтор события")

	msgs := mp.WaitFor(t, to, 1, 10*time.Second)
	require.Len(t, msgs, 1)
	assert.Equal(t, "[Alveola] Приглашение в организацию «Гимназия № 1»", msgs[0].Subject)
	text, err := mp.Text(ctx, msgs[0].ID)
	require.NoError(t, err)
	assert.Contains(t, text, "http://localhost:5173/invitations/secret-token-value")
	// Оба вызова синхронны: второе письмо, если бы оно было, Mailpit уже
	// принял бы к этому моменту.
	again, err := mp.Search(ctx, "to:"+to)
	require.NoError(t, err)
	assert.Len(t, again, 1, "второго письма нет")

	require.NoError(t, pool.InTenantTx(ctx, n.TenantID, func(tx pgx.Tx) error {
		var (
			id                      uuid.UUID
			status, masked, channel string
			alert, user             *uuid.UUID
			attempt                 int
		)
		require.NoError(t, tx.QueryRow(ctx, `
			SELECT delivery_id, status, address_masked, channel, alert_id, user_id, attempt
			FROM notifications.notification_deliveries`).Scan(&id, &status, &masked, &channel, &alert, &user, &attempt))
		assert.Equal(t, n.RequestID, id)
		assert.Equal(t, "SENT", status)
		assert.Equal(t, domain.MaskEmail(to), masked)
		assert.Equal(t, "EMAIL", channel)
		assert.Nil(t, alert, "системное уведомление — без тревоги")
		assert.Nil(t, user, "адресат — адрес, а не пользователь")
		assert.Equal(t, 1, attempt)
		return nil
	}))
}

// R1.6.5 (FR-12; 14-pricing-model.md, раздел 4): событие о пересечении
// порога 80 % — письмо КАЖДОМУ активному владельцу организации (не
// администратору и не исключённому владельцу) с ресурсом, занятым,
// пределом, процентом, устройством предела правил и ссылкой на экран
// использования; повтор того же события второго письма не даёт, другое
// событие — даёт.
func TestSendQuotaWarning_OwnersOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mp := testkit.Mailpit(t)
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(ctx, config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	clk := clock.System{}
	relay, err := email.NewSMTPRelay(config.SMTP{Addr: mp.SMTPAddr, From: "noreply@alveola.local", TLS: "none"}, clk)
	require.NoError(t, err)
	tmpl, err := email.ParseTemplates()
	require.NoError(t, err)
	svc := system.New(pool, repo.New(),
		email.New(relay, tmpl, email.Config{From: "noreply@alveola.local", BaseURL: "http://localhost:5173"}),
		clk, slog.New(slog.DiscardHandler))
	tenant := uuid.New()
	suffix := uuid.NewString()[:8]
	owner1, owner2 := "owner1-"+suffix+"@example.com", "owner2-"+suffix+"@example.com"
	admin, gone := "admin-"+suffix+"@example.com", "gone-"+suffix+"@example.com"
	tenants := tenantmocks.NewTenant(t)
	tenants.EXPECT().GetTenant(mock.Anything, tenantport.GetTenantRequest{TenantID: tenant}).
		Return(tenantport.GetTenantResponse{Tenant: tenantport.TenantInfo{TenantID: tenant, Name: "Гимназия № 1"}}, nil)
	tenants.EXPECT().ListMembers(mock.Anything, mock.Anything).Return(tenantport.ListMembersResponse{Members: []tenantport.MembershipInfo{
		{TenantID: tenant, UserID: uuid.New(), Email: owner1, Role: tenantport.RoleOwner, Status: tenantport.MemberStatusActive},
		{TenantID: tenant, UserID: uuid.New(), Email: owner2, Role: tenantport.RoleOwner, Status: tenantport.MemberStatusActive},
		{TenantID: tenant, UserID: uuid.New(), Email: admin, Role: tenantport.RoleAdmin, Status: tenantport.MemberStatusActive},
		{TenantID: tenant, UserID: uuid.New(), Email: gone, Role: tenantport.RoleOwner, Status: tenantport.MemberStatusRemoved},
	}}, nil)
	svc.SetTenants(tenants)

	device := uuid.New()
	ev := tenantport.UsageThresholdReached{TenantID: tenant, Resource: tenantport.UsageResourceRules, Current: 8, Limit: 10,
		DeviceID: &device}
	eventID := uuid.New()
	require.NoError(t, svc.SendQuotaWarning(ctx, eventID, ev))
	require.NoError(t, svc.SendQuotaWarning(ctx, eventID, ev), "повтор события")
	for _, to := range []string{owner1, owner2} {
		msgs := mp.WaitFor(t, to, 1, 10*time.Second)
		require.Len(t, msgs, 1, to)
		assert.Equal(t, "[Alveola] «Гимназия № 1»: занято 8 из 10 — правила на устройство", msgs[0].Subject)
		text, err := mp.Text(ctx, msgs[0].ID)
		require.NoError(t, err)
		assert.Contains(t, text, "занято 80 % предела тарифа")
		assert.Contains(t, text, "Устройство: "+device.String())
		assert.Contains(t, text, "http://localhost:5173/organization")
	}
	for _, to := range []string{admin, gone} {
		msgs, err := mp.Search(ctx, "to:"+to)
		require.NoError(t, err)
		assert.Empty(t, msgs, "не владельцу и исключённому — нет: %s", to)
	}

	require.NoError(t, svc.SendQuotaWarning(ctx, uuid.New(), tenantport.UsageThresholdReached{TenantID: tenant,
		Resource: tenantport.UsageResourceDevices, Current: 4, Limit: 5}))
	msgs := mp.WaitFor(t, owner1, 2, 10*time.Second)
	assert.Len(t, msgs, 2, "новое пересечение — новое письмо")
}
