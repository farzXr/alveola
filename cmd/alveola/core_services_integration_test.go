//go:build integration

package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	identitygrpc "alveola/internal/identity/adapter/grpcclient"
	identityport "alveola/internal/identity/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// serviceEnv — окружение процесса сервиса: конфигурация теста (setEnv,
// setServiceKafka, адреса сервисов) без значений монолита, которые
// сервису не положены (владелец схем, адреса слушателей монолита), и с
// его собственными — пользователь базы, адреса, имя для телеметрии.
func serviceEnv(name, dsn, grpcAddr, opsAddr string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "ALVEOLA_PG__MIGRATE_DSN", "ALVEOLA_PG__DSN", "ALVEOLA_GRPC__ADDR", "ALVEOLA_HTTP__ADDR",
			"ALVEOLA_HTTP__SUPPORT_ADDR", "ALVEOLA_HTTP__OPS_ADDR", "ALVEOLA_OTEL__SERVICE_NAME":
			continue
		}
		if strings.HasPrefix(key, "ALVEOLA_") {
			env = append(env, kv)
		}
	}
	env = append(env, "PATH="+os.Getenv("PATH"), "HOME="+os.Getenv("HOME"),
		"ALVEOLA_PG__DSN="+dsn, "ALVEOLA_GRPC__ADDR="+grpcAddr, "ALVEOLA_HTTP__OPS_ADDR="+opsAddr,
		"ALVEOLA_OTEL__SERVICE_NAME="+name)
	return append(env, extra...)
}

// Результат R2.5.6: платформа без процесса serve. Клиентский API и BFF —
// у сервиса gateway (решения о доступе — Permify, отношения переносит
// публикатор сервиса tenant), организации — у сервиса tenant, профили —
// у identity, журнал действий и сводка состояния — у admin, заявки на
// данные подхватывает планировщик; каждый — своим пользователем базы и
// своим принципалом Kafka. Права монолита на схемы tenants, profiles,
// audit и scheduler отозваны (migrate service-access), и процесс serve с
// этими значениями не запускается. Остановленный tenant — 503 по
// организации при готовом gateway.
func TestServe_CoreServices(t *testing.T) {
	a := setEnv(t)
	bins := map[string]string{}
	for _, name := range []string{"tenant", "identity", "admin", "scheduler", "gateway"} {
		bins[name] = buildService(t, name)
	}
	setServiceKafka(t)
	engine := testkit.Permify(t)
	t.Setenv("ALVEOLA_AUTHZ__ENGINE", "permify")
	t.Setenv("ALVEOLA_PERMIFY__URL", engine.URL)
	t.Setenv("ALVEOLA_PERMIFY__TOKEN", engine.Token)
	t.Setenv("ALVEOLA_PERMIFY__TENANT", engine.Tenant)
	tenantGRPC, identityGRPC, adminGRPC := freeAddr(t), freeAddr(t), freeAddr(t)
	t.Setenv("ALVEOLA_SERVICES__TENANT", tenantGRPC)
	t.Setenv("ALVEOLA_SERVICES__IDENTITY", identityGRPC)
	t.Setenv("ALVEOLA_SERVICES__ADMIN", adminGRPC)
	t.Setenv("ALVEOLA_SERVICES__SCHEDULER", "true")
	// Сервисы, которых в тесте нет: соединение ленивое, их операции — 503.
	for _, key := range []string{"DEVICES", "MONITORING", "NOTIFICATIONS", "TELEMETRY_AGGREGATION", "DEVICE_RUNTIME"} {
		t.Setenv("ALVEOLA_SERVICES__"+key, freeAddr(t))
	}

	ctx := context.Background()
	var out strings.Builder
	require.NoError(t, run(ctx, []string{"migrate", "service-access"}, &out))
	assert.Contains(t, out.String(), "tenants detached=true profiles detached=true audit detached=true scheduler detached=true")
	t.Cleanup(func() {
		owner, err := pgx.Connect(context.Background(), a.db.OwnerDSN)
		require.NoError(t, err)
		defer func() { assert.NoError(t, owner.Close(context.Background())) }()
		require.NoError(t, pg.ApplyServiceAccess(context.Background(), owner, nil))
	})
	require.ErrorIs(t, run(ctx, []string{"serve"}, &out), errCoreDetached)

	procs := []*notificationService{
		{bin: bins["tenant"], grpcAddr: tenantGRPC},
		{bin: bins["tenant"], args: []string{"outbox-publisher"}},
		{bin: bins["identity"], grpcAddr: identityGRPC},
		{bin: bins["admin"], grpcAddr: adminGRPC},
		{bin: bins["scheduler"]},
		{bin: bins["gateway"]},
	}
	dsn := map[string]string{"tenant": a.db.TenantDSN, "identity": a.db.IdentityDSN, "admin": a.db.PlatformAdminDSN,
		"scheduler": a.db.SchedulerDSN, "gateway": a.db.GatewayDSN}
	gwPublic, gwSupport := freeAddr(t), freeAddr(t)
	for _, p := range procs {
		name := p.bin[strings.LastIndex(p.bin, "/")+1:]
		p.opsAddr = freeAddr(t)
		var extra []string
		if name == "gateway" {
			extra = []string{"ALVEOLA_HTTP__ADDR=" + gwPublic, "ALVEOLA_HTTP__SUPPORT_ADDR=" + gwSupport}
		}
		p.env = serviceEnv(name, dsn[name], p.grpcAddr, p.opsAddr, extra...)
	}
	t.Cleanup(func() {
		for i := len(procs) - 1; i >= 0; i-- {
			procs[i].stop(t)
		}
	})
	for _, p := range procs {
		p.start(t)
	}
	tenantSvc, gateway := procs[0], procs[5]

	base := "http://" + gwPublic
	owner := uuid.New()
	orgID, token := createOrgWithToken(t, a, base, owner)
	setPlan(t, a, orgID, "PRO") // журнал действий — на тарифе Pro
	org := base + "/api/v1/organizations/" + orgID

	// Права владельца приходят в Permify от публикатора сервиса tenant.
	var (
		status int
		body   string
	)
	require.Eventually(t, func() bool {
		status, body = bearer(t, http.MethodGet, org+"/members", token, "")
		return status == http.StatusOK
	}, 30*time.Second, 200*time.Millisecond, body)
	assert.Contains(t, body, owner.String())

	// Журнал действий организации и сводка состояния — у сервиса admin.
	status, _, body = apiCall(t, http.MethodGet, org+"/audit-log", token, "", "")
	require.Equal(t, http.StatusOK, status, body)
	code, err := get(t.Context(), base+"/api/v1/status")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	// Профиль владельца — у сервиса identity: системный вызов без
	// x-tenant-id.
	identity, closeIdentity, err := identitygrpc.Dial(identityGRPC, config.GRPC{ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second})
	require.NoError(t, err)
	t.Cleanup(closeIdentity)
	tenantID := uuid.MustParse(orgID)
	_, err = identity.ResolveSubject(t.Context(), identityport.ResolveSubjectRequest{IdpSubjectID: owner.String(),
		Email: owner.String() + "@example.test", EmailVerified: true, TenantID: tenantID})
	require.NoError(t, err)
	admin, err := pgx.Connect(t.Context(), a.db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	var profiles int
	require.NoError(t, admin.QueryRow(t.Context(), `SELECT count(*) FROM profiles.profiles WHERE tenant_id = $1`,
		tenantID).Scan(&profiles))
	assert.Equal(t, 1, profiles, "профиль записан пользователем identity")

	// Заявка на выгрузку: событие tenant.data-request.created доходит до
	// планировщика (его строка в журнале доставок — его пользователем).
	status, body = bearer(t, http.MethodPost, org+"/data-requests", token, `{"kind":"export"}`)
	require.Equal(t, http.StatusAccepted, status, body)
	scheduler, err := pgx.Connect(t.Context(), a.db.SchedulerDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, scheduler.Close(context.Background())) })
	require.Eventually(t, func() bool {
		var n int
		require.NoError(t, scheduler.QueryRow(t.Context(),
			`SELECT count(*) FROM platform.bus_deliveries WHERE consumer LIKE 'scheduler.%'`).Scan(&n))
		return n > 0
	}, 60*time.Second, 500*time.Millisecond, "планировщик не получил заявку")
	var foreign int
	require.NoError(t, scheduler.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.bus_deliveries WHERE consumer NOT LIKE 'scheduler.%'`).Scan(&foreign))
	assert.Zero(t, foreign, "чужие строки журнала доставок не видны")

	// Остановленный tenant: операции организации — 503, gateway готов.
	tenantSvc.stop(t)
	status, body = bearer(t, http.MethodGet, org+"/members", token, "")
	assert.Equal(t, http.StatusServiceUnavailable, status, body)
	code, err = get(t.Context(), "http://"+gateway.opsAddr+"/readyz")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code, "готовность gateway не зависит от tenant")
	tenantSvc.start(t)
	require.Eventually(t, func() bool {
		status, body = bearer(t, http.MethodGet, org+"/members", token, "")
		return status == http.StatusOK
	}, 15*time.Second, 200*time.Millisecond, body)
}
