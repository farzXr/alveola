//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/crypto"
	"alveola/internal/platform/testkit"
)

// adminQuery — запрос суперпользователя к базе теста в отдельном
// соединении: учение пересоздаёт базу, и долгоживущее соединение
// оборвалось бы.
func adminQuery(t *testing.T, a addrs, query string, args []any, dest ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close(context.Background())) }()
	require.NoError(t, conn.QueryRow(t.Context(), query, args...).Scan(dest...))
}

// waitDeletion — состояние заявки на удаление, дождавшись завершения.
func waitDeletion(t *testing.T, a addrs, requestID string) string {
	t.Helper()
	var status string
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		adminQuery(t, a, `SELECT status FROM tenants.data_requests WHERE request_id = $1`, []any{requestID}, &status)
		if status == "COMPLETED" || status == "FAILED" {
			break
		}
	}
	return status
}

// US-707, FR-47a — учение восстановления: «Given организация удалена по
// требованию, When выполнено восстановление резервной копии, сделанной
// до удаления, Then зашифрованные поля удалённой организации нечитаемы;
// When проверяется журнал, Then факт уничтожения ключа зафиксирован с
// указанием оператора и основания».
//
// Копия базы снимается до заявки на удаление (клон базы при остановленном
// приложении), сага удаляет данные и уничтожает ключ, затем база
// восстанавливается из копии: строки организации и её ключ вернулись, и
// адрес владельца из копии снова читается — именно эту угрозу закрывает
// задача. alveola data replay-deletions по журналу уничтожений вне базы
// уничтожает ключ снова — адрес нечитаем, в журнале аудита (откаченном
// вместе с базой) — запись с оператором восстановления и основанием
// RESTORE_REPLAY; заявка на удаление создана заново с прежним
// идентификатором, и сага снова удаляет строки организации.
func TestServe_US707_RestoredBackupUnreadable(t *testing.T) {
	a, kc := setEnvErasure(t)
	stop := serveApp(t, a)
	base := "http://" + a.public
	kcID := kc.Admin().CreateUser(t, testkit.KeycloakClientRealm, testkit.KeycloakUser{
		Email: "drill-" + uuid.NewString()[:8] + "@example.test", EmailVerified: true,
	})
	owner := uuid.MustParse(kcID)
	orgID, _ := createOrgWithToken(t, a, base, owner)
	tenant := uuid.MustParse(orgID)
	ownerEmail := owner.String() + "@example.test"
	var sealed []byte
	adminQuery(t, a, `SELECT email_ciphertext FROM tenants.users WHERE tenant_id = $1 AND user_id = $2`,
		[]any{tenant, owner}, &sealed)
	email, err := accountEmails(t, a).Open(t.Context(), tenant, owner, sealed)
	require.NoError(t, err)
	require.Equal(t, ownerEmail, email)

	// Резервная копия — до заявки на удаление.
	stop()
	restore := testkit.BackupPostgres(t, a.db)
	stop = serveApp(t, a)

	status, body := bearer(t, http.MethodPost, base+"/api/v1/organizations/"+orgID+"/data-requests",
		a.idp.MFAToken(t, owner, tenant), `{"kind":"deletion","confirmationPhrase":"Гимназия № 1"}`)
	require.Equal(t, http.StatusAccepted, status, body)
	var created deletionJSON
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.Equal(t, "COMPLETED", waitDeletion(t, a, created.ID))
	var keys, systemEntries int
	adminQuery(t, a, `SELECT count(*) FROM platform.tenant_keys WHERE tenant_id = $1`, []any{tenant}, &keys)
	assert.Zero(t, keys, "сага уничтожила ключ")
	adminQuery(t, a, `SELECT count(*) FROM audit.audit_log WHERE tenant_id = $1 AND action = 'TENANT_KEYS_DESTROYED'
		AND actor_type = 'SYSTEM' AND reason_code = 'ORGANIZATION_DELETION_REQUEST' AND correlation_id = $2`,
		[]any{tenant, created.ID}, &systemEntries)
	assert.Equal(t, 1, systemEntries)

	// Восстановление копии: организация, её ключ и адрес владельца вернулись.
	stop()
	restore()
	var rows, requests int
	adminQuery(t, a, `SELECT (SELECT count(*) FROM tenants.users WHERE tenant_id = $1),
		(SELECT count(*) FROM platform.tenant_keys WHERE tenant_id = $1),
		(SELECT count(*) FROM tenants.data_requests WHERE tenant_id = $1),
		(SELECT count(*) FROM audit.audit_log WHERE tenant_id = $1)`, []any{tenant}, &rows, &keys, &requests, &systemEntries)
	require.Equal(t, []int{1, 1, 0, 0}, []int{rows, keys, requests, systemEntries},
		"копия до удаления: участник, ключ, ни заявки, ни записи журнала")
	emails := accountEmails(t, a)
	email, err = emails.Open(t.Context(), tenant, owner, sealed)
	require.NoError(t, err, "без повтора журнала копия читается")
	require.Equal(t, ownerEmail, email)

	// Повтор журнала уничтожений.
	operator := uuid.New()
	var out strings.Builder
	require.NoError(t, run(context.Background(), []string{"data", "replay-deletions", "--operator", operator.String()}, &out))
	assert.Contains(t, out.String(), "tenant_id: "+orgID)
	assert.Contains(t, out.String(), "request_id: "+created.ID)
	assert.Contains(t, out.String(), "keys_destroyed: 1")
	_, err = emails.Open(t.Context(), tenant, owner, sealed)
	require.ErrorIs(t, err, crypto.ErrKeyUnavailable, "адрес из копии нечитаем")
	var (
		actorType, actorID, reason, correlation, tenantStatus, requestStatus string
	)
	adminQuery(t, a, `SELECT actor_type, actor_id, reason_code, correlation_id::text FROM audit.audit_log
		WHERE tenant_id = $1 AND action = 'TENANT_KEYS_DESTROYED'`, []any{tenant}, &actorType, &actorID, &reason, &correlation)
	assert.Equal(t, []string{"PLATFORM_OPERATOR", operator.String(), "RESTORE_REPLAY", created.ID},
		[]string{actorType, actorID, reason, correlation}, "оператор и основание в журнале")
	adminQuery(t, a, `SELECT t.status, r.status FROM tenants.tenants t JOIN tenants.data_requests r USING (tenant_id)
		WHERE r.request_id = $1`, []any{created.ID}, &tenantStatus, &requestStatus)
	assert.Equal(t, []string{"PENDING_DELETION", "PENDING"}, []string{tenantStatus, requestStatus})

	// Приложение снова исполняет удаление.
	stop = serveApp(t, a)
	defer stop()
	require.Equal(t, "COMPLETED", waitDeletion(t, a, created.ID))
	adminQuery(t, a, `SELECT (SELECT count(*) FROM tenants.users WHERE tenant_id = $1)
		+ (SELECT count(*) FROM tenants.tenants WHERE tenant_id = $1)
		+ (SELECT count(*) FROM platform.tenant_keys WHERE tenant_id = $1)`, []any{tenant}, &rows)
	assert.Zero(t, rows, "строки, возвращённые копией, удалены снова")

	// Повтор журнала ещё раз — ключей нет, новой записи нет; у саги
	// после повтора ключей тоже уже не было — запись одна, оператора.
	out.Reset()
	require.NoError(t, run(context.Background(), []string{"data", "replay-deletions", "--operator", operator.String()}, &out))
	assert.Contains(t, out.String(), "keys_destroyed: 0")
	adminQuery(t, a, `SELECT count(*) FROM audit.audit_log WHERE tenant_id = $1 AND action = 'TENANT_KEYS_DESTROYED'`,
		[]any{tenant}, &systemEntries)
	assert.Equal(t, 1, systemEntries, "только запись оператора восстановления")
}
