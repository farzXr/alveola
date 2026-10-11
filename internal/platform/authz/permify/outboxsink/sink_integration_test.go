//go:build integration

package outboxsink_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"alveola/internal/platform/authz"
	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/permify/outboxsink"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

// Таблица-образец testkit.outbox (platform.create_outbox) — те же колонки,
// права и политики, что у tenants.outbox и devices.outbox.
const table = outbox.Table("testkit")

type env struct {
	pool      *pg.Pool
	admin     *pgx.Conn
	permify   testkit.PermifyTenant
	relations *relation.Writer
	dlq       *msgbus.FailedMessages
	tenant    uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, admin.Close(context.Background())) })
	w, err := relation.NewWriter(table, clock.System{})
	require.NoError(t, err)
	cipher, err := crypto.New(bytes.Repeat([]byte{7}, crypto.KeySize))
	require.NoError(t, err)
	dlq, err := msgbus.NewFailedMessages(pool, cipher, clock.System{}, sdkmetric.NewMeterProvider())
	require.NoError(t, err)
	return &env{pool: pool, admin: admin, permify: testkit.Permify(t), relations: w, dlq: dlq, tenant: uuid.New()}
}

// publisher — публикатор записей RELATION таблицы-образца в Permify от
// имени владельца типов entities.
func (e *env) publisher(t *testing.T, p testkit.PermifyTenant, entities ...string) *outbox.Publisher {
	t.Helper()
	sink, err := outboxsink.New(p.Client(t), table, entities, e.dlq,
		outboxsink.SinkOptions{MeterProvider: sdkmetric.NewMeterProvider()})
	require.NoError(t, err)
	pub, err := outbox.NewPublisher(e.pool, table, sink, outbox.PublisherOptions{
		Kinds: []outbox.Kind{outbox.KindRelation}, MeterProvider: sdkmetric.NewMeterProvider(),
	})
	require.NoError(t, err)
	return pub
}

// drain публикует, пока есть записи.
func drain(t *testing.T, p *outbox.Publisher) {
	t.Helper()
	for range 10 {
		n, err := p.PublishOnce(t.Context())
		require.NoError(t, err)
		if n == 0 {
			return
		}
	}
	t.Fatal("записи не кончились за 10 циклов")
}

func (e *env) tx(t *testing.T, fn func(tx pgx.Tx) error) {
	t.Helper()
	require.NoError(t, e.pool.InTenantTx(t.Context(), e.tenant, fn))
}

func (e *env) tuples(t *testing.T, entityType string) []string {
	t.Helper()
	got, err := e.permify.Client(t).Read(t.Context(), permify.Filter{EntityType: entityType})
	require.NoError(t, err)
	out := make([]string, 0, len(got))
	for _, tu := range got {
		out = append(out, tu.String())
	}
	return out
}

// Результат задачи: отношения синхронизируются из outbox. Смена роли
// (удаление прежней и запись новой одной записью ключа) и исключение
// применяются в порядке seq; повтор после применённого отзыва роль не
// возвращает.
func TestSink_AppliesRelationsInKeyOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	user, device := uuid.New(), uuid.New()
	ctx := t.Context()
	e.tx(t, func(tx pgx.Tx) error {
		if err := e.relations.SetOrgRole(ctx, tx, e.tenant, user, authz.OrgAdmin); err != nil {
			return err
		}
		if err := e.relations.SetOrgRole(ctx, tx, e.tenant, user, authz.OrgViewer); err != nil {
			return err
		}
		return e.relations.BindDevice(ctx, tx, e.tenant, device)
	})
	pub := e.publisher(t, e.permify, permify.TypeOrganization, permify.TypeDevice)
	drain(t, pub)

	org := "organization:" + e.tenant.String()
	assert.Equal(t, []string{org + "#viewer@user:" + user.String()}, e.tuples(t, permify.TypeOrganization),
		"прежняя роль удалена, новая записана")
	assert.Equal(t, []string{"device:" + device.String() + "#organization@" + org}, e.tuples(t, permify.TypeDevice))

	e.tx(t, func(tx pgx.Tx) error {
		if err := e.relations.RemoveOrgMember(ctx, tx, e.tenant, user); err != nil {
			return err
		}
		return e.relations.UnbindDevice(ctx, tx, e.tenant, device)
	})
	drain(t, pub)
	assert.Empty(t, e.tuples(t, permify.TypeOrganization))
	assert.Empty(t, e.tuples(t, permify.TypeDevice))

	// Повторная доставка уже применённых записей (падение публикатора до
	// отметки): состояние не меняется.
	_, err := e.admin.Exec(ctx, `UPDATE testkit.outbox SET published_at = NULL`)
	require.NoError(t, err)
	drain(t, pub)
	assert.Empty(t, e.tuples(t, permify.TypeOrganization), "отозванная роль не вернулась")
}

// Запись, которую движок отвергал бы всегда, уходит в
// platform.failed_messages и отмечается опубликованной (сверка R0.10.6,
// G1-54): ключ не задерживается навсегда, соседние записи применяются.
// Тип сущности чужого владельца — тот же дефект.
func TestSink_DefectToDeadLetters(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	w, err := outbox.NewWriter(table, clock.System{})
	require.NoError(t, err)
	var bad, foreign outbox.Message
	device := uuid.New()
	e.tx(t, func(tx pgx.Tx) error {
		// Сущности rule в схеме нет (authorization-model.md, раздел 1.1).
		bad, err = w.Enqueue(ctx, tx, outbox.Message{TenantID: e.tenant, Key: "rule:R#organization", Kind: outbox.KindRelation,
			Op: outbox.OpWrite, Payload: json.RawMessage(`{"write":{"entity":{"type":"rule","id":"R"},"relation":"organization",
			"subject":{"type":"organization","id":"` + e.tenant.String() + `"}}}`)})
		if err != nil {
			return err
		}
		// Организация — тип tenants.outbox, а получатель — устройств.
		foreign, err = w.Enqueue(ctx, tx, outbox.Message{TenantID: e.tenant, Key: "organization:T#role@user:U",
			Kind: outbox.KindRelation, Op: outbox.OpWrite, Payload: json.RawMessage(`{"write":{"entity":{"type":"organization",
			"id":"T"},"relation":"owner","subject":{"type":"user","id":"U"}}}`)})
		if err != nil {
			return err
		}
		return e.relations.BindDevice(ctx, tx, e.tenant, device)
	})
	drain(t, e.publisher(t, e.permify, permify.TypeDevice))

	assert.Len(t, e.tuples(t, permify.TypeDevice), 1, "соседняя запись применена")
	assert.Empty(t, e.tuples(t, permify.TypeOrganization), "чужой тип не записан")
	for _, m := range []outbox.Message{bad, foreign} {
		var published bool
		require.NoError(t, e.admin.QueryRow(ctx, `SELECT published_at IS NOT NULL FROM testkit.outbox WHERE id = $1`, m.ID).
			Scan(&published))
		assert.True(t, published, "дефектная запись не держит ключ")
		var class, consumer string
		var replayable bool
		require.NoError(t, e.admin.QueryRow(ctx, `
			SELECT failure_class, consumer_group, replayable FROM platform.failed_messages WHERE id = $1`,
			msgbus.DeadLetterID(outboxsink.RelationConsumer, m.ID)).Scan(&class, &consumer, &replayable))
		assert.Equal(t, string(msgbus.FailureSchemaInvalid), class)
		assert.Equal(t, outboxsink.RelationConsumer, consumer)
		assert.False(t, replayable)
	}
}

// Отказ движка — временный: записи остаются неопубликованными с причиной
// и отсрочкой, после восстановления применяются.
func TestSink_EngineFailureRetried(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	user := uuid.New()
	e.tx(t, func(tx pgx.Tx) error { return e.relations.SetOrgRole(ctx, tx, e.tenant, user, authz.OrgOwner) })

	broken := e.permify
	broken.Token = "wrong"
	_, err := e.publisher(t, broken, permify.TypeOrganization).PublishOnce(ctx)
	require.Error(t, err)
	var published bool
	var lastError *string
	require.NoError(t, e.admin.QueryRow(ctx, `SELECT published_at IS NOT NULL, last_error FROM testkit.outbox`).
		Scan(&published, &lastError))
	assert.False(t, published)
	require.NotNil(t, lastError)
	assert.Contains(t, *lastError, "permify")

	_, err = e.admin.Exec(ctx, `UPDATE testkit.outbox SET locked_until = NULL`)
	require.NoError(t, err)
	drain(t, e.publisher(t, e.permify, permify.TypeOrganization))
	assert.Len(t, e.tuples(t, permify.TypeOrganization), 1)
}
