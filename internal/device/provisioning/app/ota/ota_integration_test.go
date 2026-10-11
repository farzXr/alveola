//go:build integration

package ota_test

import (
	"context"
	"crypto/rsa"
	"io"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	provisioningrepo "alveola/internal/device/provisioning/adapter/repo"
	"alveola/internal/device/provisioning/app/ota"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

type env struct {
	svc     *ota.Service
	bucket  *objectstore.Bucket
	admin   *pgx.Conn
	trusted []*rsa.PublicKey
	key     *rsa.PrivateKey
}

func newEnv(t *testing.T, maxAttempts int) *env {
	t.Helper()
	db := testkit.PostgresDatabase(t)
	pool, closePool, err := pg.New(t.Context(), config.PG{DSN: config.Secret(db.AppDSN), MaxConns: 4})
	require.NoError(t, err)
	t.Cleanup(closePool)
	admin, err := pgx.Connect(t.Context(), db.AdminDSN)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close(context.Background()) }) //nolint:errcheck // тест
	s := testkit.ObjectStore(t)
	bucket, err := objectstore.Open(s.Config(), s.Bucket)
	require.NoError(t, err)
	key := testkit.FirmwareSigningKey(t, 0)
	return &env{
		svc:     ota.New(pool, provisioningrepo.Firmware{}, bucket, maxAttempts, clock.System{}, nil),
		bucket:  bucket,
		admin:   admin,
		trusted: []*rsa.PublicKey{&key.PublicKey},
		key:     key,
	}
}

// image — подписанный доверенным ключом образ версии v.
func (e *env) image(t *testing.T, v string, sv uint32) []byte {
	t.Helper()
	return testkit.SignFirmware(t, testkit.FirmwareImage{Version: v, SecureVersion: sv}.Build(), e.key)
}

// device — устройство в реестре (выпущенное, непривязанное).
func (e *env) device(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := e.admin.Exec(t.Context(), `INSERT INTO devices.devices (device_id, serial_number, status)
		VALUES ($1, $2, 'PROVISIONED')`, id, "ALV-"+id.String()[:8])
	require.NoError(t, err)
	return id
}

func (e *env) publish(t *testing.T, v string, sv uint32) domain.Release {
	t.Helper()
	r, err := e.svc.Publish(t.Context(), e.image(t, v, sv), e.trusted)
	require.NoError(t, err)
	return r
}

func (e *env) check(t *testing.T, id uuid.UUID, current string) (ota.Offer, bool) {
	t.Helper()
	o, ok, err := e.svc.Check(t.Context(), id, current)
	require.NoError(t, err)
	return o, ok
}

// TC-FR19b-02 (сторона сервера), FR-19b: образ публикуется только с
// подписью доверенного ключа; более ранняя или та же версия и понижение
// secure_version отклоняются (409); повтор публикации того же файла — тот
// же выпуск. Образ — в объектном хранилище, байт в байт.
func TestPublish_SignatureAndDowngrade(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 3)
	img := e.image(t, "0.3.0", 1)
	r, err := e.svc.Publish(t.Context(), img, e.trusted)
	require.NoError(t, err)
	assert.Equal(t, "0.3.0", r.Version.String())
	assert.Equal(t, 1, r.SecureVersion)
	body, size, err := e.bucket.Get(t.Context(), r.ObjectKey)
	require.NoError(t, err)
	got, err := io.ReadAll(body)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	assert.Equal(t, int64(len(img)), size)
	assert.Equal(t, img, got)

	again, err := e.svc.Publish(t.Context(), img, e.trusted)
	require.NoError(t, err)
	assert.Equal(t, r.ID, again.ID, "повтор публикации того же файла")

	for name, c := range map[string]struct {
		img  []byte
		kind apperr.Kind
	}{
		"более ранняя версия":       {e.image(t, "0.2.9", 1), apperr.Conflict},
		"та же версия, другой файл": {testkit.SignFirmware(t, testkit.FirmwareImage{Version: "0.3.0", SecureVersion: 1, Size: 20000}.Build(), e.key), apperr.Conflict},
		"понижение secure_version":  {e.image(t, "0.4.0", 0), apperr.Conflict},
		"чужой ключ":                {testkit.SignFirmware(t, testkit.FirmwareImage{Version: "0.4.0", SecureVersion: 1}.Build(), testkit.FirmwareSigningKey(t, 1)), apperr.Invalid},
		"без подписи":               {testkit.FirmwareImage{Version: "0.4.0", SecureVersion: 1}.Build(), apperr.Invalid},
	} {
		_, err := e.svc.Publish(t.Context(), c.img, e.trusted)
		assert.Equal(t, c.kind, apperr.KindOf(err), "%s: %v", name, err)
	}
	releases, err := e.svc.Releases(t.Context())
	require.NoError(t, err)
	require.Len(t, releases, 1)

	next := e.publish(t, "0.10.0", 2)
	releases, err = e.svc.Releases(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{next.ID, r.ID}, []uuid.UUID{releases[0].ID, releases[1].ID}, "0.10.0 новее 0.3.0")
}

// US-307: выкат по группам — сначала явная группа (доля 0), затем доля
// парка; устройство новее выпуска предложения не получает; загрузка —
// только предложенного образа; успех отмечается отчётом и проверкой с
// новой версией.
func TestRollout_Groups(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 3)
	r := e.publish(t, "0.3.0", 1)
	sample, other, newer := e.device(t), e.device(t), e.device(t)
	rollout, err := e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.3.0", Devices: []uuid.UUID{sample}})
	require.NoError(t, err)
	assert.Equal(t, domain.RolloutRunning, rollout.State)

	offer, ok := e.check(t, sample, "0.2.0")
	require.True(t, ok, "устройство-образец в явной группе")
	assert.Equal(t, ota.Offer{ReleaseID: r.ID, Version: "0.3.0", SecureVersion: 1, Size: r.Size, SHA256: r.SHA256}, offer)
	_, ok = e.check(t, other, "0.2.0")
	assert.False(t, ok, "вне группы при доле 0")

	_, _, err = e.svc.Image(t.Context(), other, r.ID)
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err), "образ — только предложенному")
	body, rel, err := e.svc.Image(t.Context(), sample, r.ID)
	require.NoError(t, err)
	data, err := io.ReadAll(body)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	assert.Len(t, data, rel.Size)

	require.NoError(t, e.svc.Report(t.Context(), sample, r.ID, domain.OutcomeSucceeded, ""))
	_, ok = e.check(t, sample, "0.3.0")
	assert.False(t, ok, "обновлённое устройство")

	full := 100
	_, err = e.svc.ChangeRollout(t.Context(), ota.Change{Percent: &full})
	require.NoError(t, err)
	_, ok = e.check(t, other, "0.2.0")
	assert.True(t, ok, "доля 100 % — весь парк")
	_, ok = e.check(t, newer, "0.4.0")
	assert.False(t, ok, "понижение не предлагается")
	// Отчёт мог потеряться: устройство на новой версии — успех.
	_, ok = e.check(t, other, "0.3.0")
	assert.False(t, ok)

	st, err := e.svc.RolloutStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, st.GroupSize)
	assert.Equal(t, map[domain.UpdateState]int{domain.UpdateSucceeded: 2}, st.Devices)
	assert.Equal(t, "0.3.0", st.Release.Version.String())

	// Один активный выкат: следующий — после завершения текущего.
	e.publish(t, "0.4.0", 1)
	_, err = e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.4.0", Percent: 10})
	assert.Equal(t, apperr.Conflict, apperr.KindOf(err))
	_, err = e.svc.ChangeRollout(t.Context(), ota.Change{State: domain.RolloutCompleted})
	require.NoError(t, err)
	_, err = e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.4.0", Percent: 10})
	require.NoError(t, err)
}

// Остановка выката: откат образа на устройстве (порог 1) останавливает
// выкат — остальные не получают ни предложения, ни образа; возобновление —
// решение ответственного за выпуск. Устройству, на котором образ
// откатился, он больше не предлагается.
func TestRollout_StopsOnFailures(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 3)
	r := e.publish(t, "0.3.0", 1)
	a, b := e.device(t), e.device(t)
	_, err := e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.3.0", Devices: []uuid.UUID{a, b}})
	require.NoError(t, err)
	_, ok := e.check(t, a, "0.2.0")
	require.True(t, ok)
	_, ok = e.check(t, b, "0.2.0")
	require.True(t, ok)

	require.NoError(t, e.svc.Report(t.Context(), a, r.ID, domain.OutcomeRolledBack, "ESP_OTA_IMG_ABORTED"))
	st, err := e.svc.RolloutStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, domain.RolloutPaused, st.Rollout.State)
	assert.Equal(t, domain.PauseFailureThreshold, st.Rollout.PauseReason)
	assert.Equal(t, 1, st.Failures)

	_, ok = e.check(t, b, "0.2.0")
	assert.False(t, ok, "остановленный выкат не предлагает")
	_, _, err = e.svc.Image(t.Context(), b, r.ID)
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err), "и не отдаёт образ")

	two := 2
	_, err = e.svc.ChangeRollout(t.Context(), ota.Change{State: domain.RolloutRunning, MaxFailures: &two})
	require.NoError(t, err)
	_, ok = e.check(t, b, "0.2.0")
	assert.True(t, ok)
	_, ok = e.check(t, a, "0.2.0")
	assert.False(t, ok, "откатившийся образ не повторяется")

	// Отчёт о чужом выпуске — 404.
	err = e.svc.Report(t.Context(), b, uuid.New(), domain.OutcomeSucceeded, "")
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
}

// Неудачная загрузка повторяется до firmware.max_attempts предложений;
// исчерпанные попытки — отказ, учитываемый в порог.
func TestRollout_Attempts(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 2)
	r := e.publish(t, "0.3.0", 1)
	d := e.device(t)
	_, err := e.svc.StartRollout(t.Context(), ota.StartRequest{Version: "0.3.0", Devices: []uuid.UUID{d}, MaxFailures: 5})
	require.NoError(t, err)
	_, ok := e.check(t, d, "0.2.0")
	require.True(t, ok)
	_, ok = e.check(t, d, "0.2.0")
	require.True(t, ok, "перезагрузка до загрузки — то же предложение")
	require.NoError(t, e.svc.Report(t.Context(), d, r.ID, domain.OutcomeFailed, "ESP_ERR_HTTP_CONNECT"))
	require.NoError(t, e.svc.Report(t.Context(), d, r.ID, domain.OutcomeFailed, "ESP_ERR_HTTP_CONNECT"), "повтор отчёта")
	_, ok = e.check(t, d, "0.2.0")
	require.True(t, ok, "вторая попытка")
	require.NoError(t, e.svc.Report(t.Context(), d, r.ID, domain.OutcomeFailed, "ESP_ERR_OTA_VALIDATE_FAILED"))
	_, ok = e.check(t, d, "0.2.0")
	assert.False(t, ok, "попытки исчерпаны")
	st, err := e.svc.RolloutStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, st.Failures)
	assert.Equal(t, domain.RolloutRunning, st.Rollout.State, "порог 5 не достигнут")

	// Устройство вне реестра в группе — 404; неверная доля — 422.
	_, err = e.svc.ChangeRollout(t.Context(), ota.Change{AddDevices: []uuid.UUID{uuid.New()}})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
	bad := 101
	_, err = e.svc.ChangeRollout(t.Context(), ota.Change{Percent: &bad})
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))
	_, ok = e.check(t, e.device(t), "devicesim-0.2.0")
	assert.False(t, ok, "версия не MAJOR.MINOR.PATCH — обновления нет")
}
