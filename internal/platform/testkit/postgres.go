package testkit

import (
	"context"
	_ "embed" // таблицы-образцы изоляции и outbox
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	pgmigrations "alveola/migrations/postgres"
)

// tenantProbeSQL создаёт таблицу-образец testkit.tenant_probe — шаблон
// защиты таблицы организации, на котором проверяются pg и набор
// изоляции, пока в схеме нет таблиц модулей.
//
//go:embed sql/tenant_probe.sql
var tenantProbeSQL string

// testkitOutboxSQL создаёт исходящую таблицу-образец testkit.outbox
// функцией platform.create_outbox (R0.2.8) — той же, которой миграции
// модулей создают свои outbox. Выполняется после tenantProbeSQL: схема
// testkit создаётся там.
//
//go:embed sql/testkit_outbox.sql
var testkitOutboxSQL string

// Учётные данные тестового сервера. Пароли пользователей входа
// передаются в deploy/postgres/bootstrap.sql так же, как в dev и в
// кластере.
const (
	pgSuperUser     = "postgres"
	pgSuperPassword = "postgres"
	pgOwnerUser     = "alveola_owner"
	pgOwnerPassword = "alveola_owner"
	pgAppUser       = "alveola"
	pgAppPassword   = "alveola"

	pgNotificationsUser     = "alveola_notifications"
	pgNotificationsPassword = "alveola_notifications"
	pgIngestionUser         = "alveola_ingestion"
	pgIngestionPassword     = "alveola_ingestion"
	pgMonitoringUser        = "alveola_monitoring"
	pgMonitoringPassword    = "alveola_monitoring"
	pgRuntimeUser           = "alveola_runtime"
	pgRuntimePassword       = "alveola_runtime"
	pgDevicesUser           = "alveola_devices"
	pgDevicesPassword       = "alveola_devices"
	pgTenantUser            = "alveola_tenant"
	pgTenantPassword        = "alveola_tenant"
	pgIdentityUser          = "alveola_identity"
	pgIdentityPassword      = "alveola_identity"
	pgAdminUser             = "alveola_admin"
	pgAdminPassword         = "alveola_admin"
	pgSchedulerUser         = "alveola_scheduler"
	pgSchedulerPassword     = "alveola_scheduler"
	pgGatewayUser           = "alveola_gateway"
	pgGatewayPassword       = "alveola_gateway"
	// pgTemplateDB — база, созданная bootstrap.sql. Из неё клонируется
	// база каждого теста. К шаблону никто не подключается: CREATE
	// DATABASE ... TEMPLATE отказывает, если у шаблона есть сеансы.
	pgTemplateDB = "alveola"
)

// PostgresDB — база PostgreSQL, выделенная одному тесту.
type PostgresDB struct {
	// Name — имя базы.
	Name string
	// AppDSN — пользователь приложения alveola (конфигурация pg.dsn).
	AppDSN string
	// NotificationsDSN — пользователь сервиса Notifications (R2.5.1).
	NotificationsDSN string
	// IngestionDSN — пользователь сервиса Telemetry Ingestion (R2.5.3).
	IngestionDSN string
	// MonitoringDSN — пользователь сервиса Monitoring & Rules (R2.5.4).
	MonitoringDSN string
	// RuntimeDSN — пользователь сервиса Device Runtime (R2.5.4).
	RuntimeDSN string
	// DevicesDSN — пользователь сервиса devices (R2.5.5).
	DevicesDSN string
	// Пользователи сервисов R2.5.6: tenant, identity, admin, планировщик и
	// Gateway.
	TenantDSN        string
	IdentityDSN      string
	PlatformAdminDSN string
	SchedulerDSN     string
	GatewayDSN       string
	// OwnerDSN — владелец схем alveola_owner, от которого выполняются
	// миграции (конфигурация pg.migrate_dsn).
	OwnerDSN string
	// AdminDSN — суперпользователь контейнера. Только для проверок
	// самого теста (например, чтение pg_roles); код приложения с ним не
	// работает.
	AdminDSN string
}

type pgServer struct {
	container *tcpostgres.PostgresContainer
	host      string
	port      string
	seq       atomic.Int64
}

var pgStart = sync.OnceValues(startPostgres)

// Postgres возвращает DSN пользователя приложения alveola к свежей базе,
// созданной для этого теста из шаблона. База удаляется по завершении
// теста.
func Postgres(t testing.TB) string {
	t.Helper()
	return PostgresDatabase(t).AppDSN
}

// PostgresDatabase — то же, что Postgres, но со всеми DSN базы: для
// миграций нужен владелец схем, для проверок — суперпользователь.
func PostgresDatabase(t testing.TB) PostgresDB {
	t.Helper()
	srv, err := pgStart()
	if err != nil {
		t.Fatalf("testkit: запуск PostgreSQL: %v", err)
	}
	db, err := srv.createDatabase(t.Context())
	if err != nil {
		t.Fatalf("testkit: создание базы PostgreSQL: %v", err)
	}
	t.Cleanup(func() {
		// t.Context() к этому моменту отменён: удаление — со своим.
		ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
		defer cancel()
		if err := srv.dropDatabase(ctx, db.Name); err != nil {
			t.Errorf("testkit: удаление базы %s: %v", db.Name, err)
		}
	})
	return db
}

func startPostgres() (*pgServer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	root, err := repoRoot()
	if err != nil {
		return nil, err
	}

	c, err := tcpostgres.Run(ctx, PostgresImage,
		tcpostgres.WithDatabase("postgres"),
		tcpostgres.WithUsername(pgSuperUser),
		tcpostgres.WithPassword(pgSuperPassword),
		tcpostgres.BasicWaitStrategies(),
		// Тот же скрипт, что в dev (deploy/postgres/initdb.sh) и в
		// кластере: расхождение пользователей между тестом и
		// эксплуатацией — ровно то, что набор изоляции обязан ловить.
		testcontainers.WithFiles(testcontainers.ContainerFile{
			HostFilePath:      filepath.Join(root, "deploy", "postgres", "bootstrap.sql"),
			ContainerFilePath: "/alveola/bootstrap.sql",
			FileMode:          0o644,
		}),
	)
	if c != nil {
		registerStop(func(context.Context) error { return testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		return nil, fmt.Errorf("контейнер %s: %w", PostgresImage, err)
	}

	if err := runBootstrap(ctx, c); err != nil {
		return nil, err
	}

	host, err := c.Host(ctx)
	if err != nil {
		return nil, err
	}
	port, err := c.MappedPort(ctx, "5432/tcp")
	if err != nil {
		return nil, err
	}
	srv := &pgServer{container: c, host: host, port: port.Port()}
	if err := srv.prepareTemplate(ctx); err != nil {
		return nil, err
	}
	return srv, nil
}

// prepareTemplate применяет миграции к шаблону один раз на контейнер —
// от владельца схем, как в dev и в кластере, — и создаёт таблицы-образцы
// (sql/*.sql в порядке имён — тот же порядок, что в scripts/gen-db.sh).
// Каждая база теста клонируется уже со схемой, групповые роли общие для
// кластера. Соединения с шаблоном закрываются до первого клонирования:
// CREATE DATABASE ... TEMPLATE отказывает, если у шаблона есть сеансы.
func (s *pgServer) prepareTemplate(ctx context.Context) (err error) {
	dsn := s.dsn(pgOwnerUser, pgOwnerPassword, pgTemplateDB)
	if err := pgmigrations.Run(ctx, dsn, pgmigrations.CommandUp, io.Discard); err != nil {
		return fmt.Errorf("миграции шаблона: %w", err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close(context.WithoutCancel(ctx))) }()
	for _, q := range []struct{ name, sql string }{
		{"tenant_probe.sql", tenantProbeSQL},
		{"testkit_outbox.sql", testkitOutboxSQL},
	} {
		if _, err := conn.Exec(ctx, q.sql); err != nil {
			return fmt.Errorf("таблица-образец %s: %w", q.name, err)
		}
	}
	return nil
}

// runBootstrap выполняет bootstrap.sql внутри контейнера через psql:
// скрипт использует переменные psql и \gexec, поэтому выполнить его
// драйвером нельзя.
func runBootstrap(ctx context.Context, c *tcpostgres.PostgresContainer) error {
	code, out, err := c.Exec(ctx, []string{
		"psql", "-v", "ON_ERROR_STOP=1",
		"-U", pgSuperUser, "-d", "postgres",
		"-v", "owner_password=" + pgOwnerPassword,
		"-v", "app_password=" + pgAppPassword,
		"-v", "notifications_password=" + pgNotificationsPassword,
		"-v", "ingestion_password=" + pgIngestionPassword,
		"-v", "monitoring_password=" + pgMonitoringPassword,
		"-v", "runtime_password=" + pgRuntimePassword,
		"-v", "devices_password=" + pgDevicesPassword,
		"-v", "tenant_password=" + pgTenantPassword,
		"-v", "identity_password=" + pgIdentityPassword,
		"-v", "admin_password=" + pgAdminPassword,
		"-v", "scheduler_password=" + pgSchedulerPassword,
		"-v", "gateway_password=" + pgGatewayPassword,
		"-f", "/alveola/bootstrap.sql",
	})
	if err != nil {
		return fmt.Errorf("bootstrap.sql: %w", err)
	}
	output, err := io.ReadAll(out)
	if err != nil {
		return fmt.Errorf("bootstrap.sql: чтение вывода psql: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("bootstrap.sql: psql завершился с кодом %d: %s", code, output)
	}
	return nil
}

func (s *pgServer) dsn(user, password, db string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     net.JoinHostPort(s.host, s.port),
		Path:     "/" + db,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}

func (s *pgServer) createDatabase(ctx context.Context) (_ PostgresDB, err error) {
	name := fmt.Sprintf("test_%d", s.seq.Add(1))

	conn, err := pgx.Connect(ctx, s.dsn(pgSuperUser, pgSuperPassword, "postgres"))
	if err != nil {
		return PostgresDB{}, err
	}
	// WithoutCancel: соединение закрывается и тогда, когда ctx уже отменён.
	defer func() { err = errors.Join(err, conn.Close(context.WithoutCancel(ctx))) }()

	ident := pgx.Identifier{name}.Sanitize()
	// Права на базу (datacl) шаблоном не копируются: у клона CONNECT
	// снова выдан PUBLIC. Поэтому права из bootstrap.sql повторяются для
	// каждой базы — иначе тест проверял бы более слабую конфигурацию, чем
	// работает в dev и в кластере.
	stmts := []string{
		fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s OWNER %s",
			ident, pgx.Identifier{pgTemplateDB}.Sanitize(), pgx.Identifier{pgOwnerUser}.Sanitize()),
		fmt.Sprintf("REVOKE ALL ON DATABASE %s FROM PUBLIC", ident),
		fmt.Sprintf("GRANT CONNECT, TEMPORARY ON DATABASE %s TO %s", ident, pgx.Identifier{pgAppUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgNotificationsUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgIngestionUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgMonitoringUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgRuntimeUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgDevicesUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgTenantUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgIdentityUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgAdminUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgSchedulerUser}.Sanitize()),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident, pgx.Identifier{pgGatewayUser}.Sanitize()),
	}
	for _, q := range stmts {
		if _, err := conn.Exec(ctx, q); err != nil {
			return PostgresDB{}, fmt.Errorf("%s: %w", q, err)
		}
	}

	return PostgresDB{
		Name:             name,
		AppDSN:           s.dsn(pgAppUser, pgAppPassword, name),
		NotificationsDSN: s.dsn(pgNotificationsUser, pgNotificationsPassword, name),
		IngestionDSN:     s.dsn(pgIngestionUser, pgIngestionPassword, name),
		MonitoringDSN:    s.dsn(pgMonitoringUser, pgMonitoringPassword, name),
		RuntimeDSN:       s.dsn(pgRuntimeUser, pgRuntimePassword, name),
		DevicesDSN:       s.dsn(pgDevicesUser, pgDevicesPassword, name),
		TenantDSN:        s.dsn(pgTenantUser, pgTenantPassword, name),
		IdentityDSN:      s.dsn(pgIdentityUser, pgIdentityPassword, name),
		PlatformAdminDSN: s.dsn(pgAdminUser, pgAdminPassword, name),
		SchedulerDSN:     s.dsn(pgSchedulerUser, pgSchedulerPassword, name),
		GatewayDSN:       s.dsn(pgGatewayUser, pgGatewayPassword, name),
		OwnerDSN:         s.dsn(pgOwnerUser, pgOwnerPassword, name),
		AdminDSN:         s.dsn(pgSuperUser, pgSuperPassword, name),
	}, nil
}

func (s *pgServer) dropDatabase(ctx context.Context, name string) (err error) {
	conn, err := pgx.Connect(ctx, s.dsn(pgSuperUser, pgSuperPassword, "postgres"))
	if err != nil {
		return err
	}
	// WithoutCancel: соединение закрывается и тогда, когда ctx уже отменён.
	defer func() { err = errors.Join(err, conn.Close(context.WithoutCancel(ctx))) }()
	// WITH (FORCE) закрывает сеансы, которые тест не закрыл сам (пул,
	// забытый в обработчике ошибки), — иначе DROP ждал бы их вечно.
	_, err = conn.Exec(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", pgx.Identifier{name}.Sanitize()))
	return err
}
