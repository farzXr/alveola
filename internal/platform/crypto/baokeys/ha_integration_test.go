//go:build integration

package baokeys_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/crypto"
	"alveola/internal/platform/crypto/baokeys"
	"alveola/internal/platform/openbao"
	"alveola/internal/platform/testkit"
)

const (
	// haRounds — проходов на манифесте. Ведомый узнаёт о фиксации записи со
	// следующим AppendEntries главного: без потока записи это 50–100 мс
	// (CommitTimeout raft), так что на конфигурации с чтением с реплики промах
	// даёт почти каждый проход. На манифесте запас нужен для другого:
	// устаревшее чтение не должно появиться ни разу.
	haRounds = 300
	// haControlRounds — проходов контрольного теста: проход там ждёт реплику.
	haControlRounds = 40
	// haSwitch — строка манифеста, которую убирает контрольный тест.
	haSwitch = "disable_standby_reads = true"
	haWait   = 10 * time.Second
	haTick   = 10 * time.Millisecond
)

// splitAddr — адрес, за которым чтения (GET, LIST) уходят на узел read, а
// записи на узел write: так Service openbao в худшем случае разводит запросы
// по разным подам.
func splitAddr(t *testing.T, write, read string) string {
	t.Helper()
	w, err := url.Parse(write)
	require.NoError(t, err)
	r, err := url.Parse(read)
	require.NoError(t, err)
	srv := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		if pr.In.Method == http.MethodGet || pr.In.Method == "LIST" {
			pr.SetURL(r)
			return
		}
		pr.SetURL(w)
	}})
	t.Cleanup(srv.Close)
	return srv.URL
}

// haStores — хранилище с записью на главный узел и чтением с ведомого и
// хранилище только на главном: оно показывает истинное состояние.
func haStores(t *testing.T, c *testkit.OpenBaoCluster, standby int) (split, truth *baokeys.Store) {
	t.Helper()
	cfg := c.Keys(t)
	leader, err := openbao.New(cfg)
	require.NoError(t, err)
	cfg.Addr = splitAddr(t, c.Addrs[c.Leader], c.Addrs[standby])
	client, err := openbao.New(cfg)
	require.NoError(t, err)
	return baokeys.New(client.KV(cfg.KeysMount), nil), baokeys.New(leader.KV(cfg.KeysMount), nil)
}

// staleness — сколько проходов наткнулись на чтение, отставшее от записи.
type staleness struct {
	// sealAfterCreate — первый Seal организации: ключ создан и не прочитан
	// (ErrKeyUnavailable, 500 на POST /organizations).
	sealAfterCreate int
	// rotateAfterRotate — вторая ротация подряд посчитала номер по старой
	// версии и упёрлась в занятый номер. Ошибка двух видов: запись поверх
	// существующего политика отвергает с 403 (KV.Create), и если проверочное
	// чтение тоже отстало, причина остаётся «доступ запрещён».
	rotateAfterRotate int
	// openAfterDestroy — уничтоженный ключ расшифровал поле.
	openAfterDestroy int
	// leakedVersion — Destroy сразу после Rotate не увидел новую версию и
	// оставил её в хранилище.
	leakedVersion int
}

// measure прогоняет четыре сценария независимо друг от друга: промах одного
// не мешает считать другие. Отказы, не похожие на устаревшее чтение, роняют
// тест: счётчики считают только то, что называют.
func measure(t *testing.T, split, truth *baokeys.Store, rounds int) staleness {
	t.Helper()
	ctx := t.Context()
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, split)
	require.NoError(t, err)
	plain, aad := []byte("owner@example.test"), []byte("email")
	var s staleness
	for range rounds {
		_, err := keys.Seal(ctx, uuid.New(), plain, aad)
		if errors.Is(err, crypto.ErrKeyUnavailable) {
			s.sealAfterCreate++
		} else {
			require.NoError(t, err)
		}

		rotated := uuid.New()
		_, err = keys.Rotate(ctx, rotated)
		require.NoError(t, err)
		if _, err = keys.Rotate(ctx, rotated); err != nil {
			require.Regexp(t, "уже создана|доступ запрещён", err.Error())
			s.rotateAfterRotate++
		}

		tenant, sealed := sealVisible(ctx, t, split, truth)
		require.NoError(t, truth.Destroy(ctx, tenant))
		if _, err = keys.Open(ctx, tenant, sealed, aad); err == nil {
			s.openAfterDestroy++
		} else {
			require.ErrorIs(t, err, crypto.ErrKeyUnavailable)
		}

		leaked := uuid.New()
		_, err = keys.Rotate(ctx, leaked)
		require.NoError(t, err)
		require.NoError(t, split.Destroy(ctx, leaked))
		vs, err := truth.Versions(ctx, leaked)
		require.NoError(t, err)
		if len(vs) > 0 {
			s.leakedVersion++
		}
	}
	return s
}

// sealVisible шифрует значение новой организации и ждёт, пока ключ не станет
// виден читателю split.
func sealVisible(ctx context.Context, t *testing.T, split, truth *baokeys.Store) (uuid.UUID, []byte) {
	t.Helper()
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, truth)
	require.NoError(t, err)
	tenant := uuid.New()
	sealed, err := keys.Seal(ctx, tenant, []byte("owner@example.test"), []byte("email"))
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		_, ok, err := split.Version(ctx, tenant, 1)
		return err == nil && ok
	}, haWait, haTick)
	return tenant, sealed
}

// isolated — организация с уничтоженным ключом и организация с живым ключом,
// узел standby отрезан от кластера до уничтожения.
type isolated struct {
	destroyed, alive string // пути версий ключа в API
	token            string
}

func isolate(t *testing.T, c *testkit.OpenBaoCluster, standby int) isolated {
	t.Helper()
	ctx := t.Context()
	cfg := c.Keys(t)
	client, err := openbao.New(cfg)
	require.NoError(t, err)
	store := baokeys.New(client.KV(cfg.KeysMount), nil)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, store)
	require.NoError(t, err)
	path := func(tenant uuid.UUID) string { return cfg.KeysMount + "/data/" + tenant.String() + "/v1" }
	gone, alive := uuid.New(), uuid.New()
	for _, tenant := range []uuid.UUID{gone, alive} {
		_, err := keys.Seal(ctx, tenant, []byte("owner@example.test"), []byte("email"))
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			_, ok, err := c.LocalGet(ctx, standby, cfg.Token.Reveal(), path(tenant))
			return err == nil && ok
		}, haWait, haTick)
	}
	require.NoError(t, c.Isolate(ctx, standby))
	require.NoError(t, store.Destroy(ctx, gone))
	// Без ответа API проверки ниже прошли бы и на дефекте.
	_, ok, err := c.LocalGet(ctx, standby, "", "sys/health?standbyok=true")
	require.NoError(t, err)
	require.True(t, ok, "API отрезанного узла не отвечает")
	return isolated{destroyed: path(gone), alive: path(alive), token: cfg.Token.Reveal()}
}

// TC-KEYS-04. Манифест: запись на главный узел, чтение через ведомый — ни одно
// чтение не отстаёт от записи: первый Seal организации, ротация подряд, Open
// после уничтожения, Destroy после ротации.
func TestHA_Manifest_ReadsAfterWrite(t *testing.T) {
	c := testkit.NewOpenBaoCluster(t, testkit.OpenBaoManifestHCL(t))
	split, truth := haStores(t, c, c.Standbys()[0])
	s := measure(t, split, truth, haRounds)
	t.Logf("устаревших чтений за %d проходов: %+v", haRounds, s)
	assert.Equal(t, staleness{}, s)
}

// TC-KEYS-04. Манифест: ведомый, отрезанный от кластера, не отвечает на чтение
// своей копией: ни уничтоженным ключом, ни живым. Запрос кончается ошибкой.
func TestHA_Manifest_IsolatedStandby(t *testing.T) {
	c := testkit.NewOpenBaoCluster(t, testkit.OpenBaoManifestHCL(t))
	standby := c.Standbys()[0]
	iso := isolate(t, c, standby)
	for _, path := range []string{iso.destroyed, iso.alive} {
		body, ok, err := c.LocalGet(t.Context(), standby, iso.token, path)
		require.NoError(t, err)
		assert.False(t, ok, "отрезанный ведомый ответил копией: %s", body)
		t.Logf("ответ отрезанного ведомого: %s", body)
	}
}

// haSnapshotSave — снимок прямо с узла, без поиска главного.
const haSnapshotSave = "bao operator raft snapshot save /tmp/direct.snap"

// snapshotScript — скрипт задания openbao-snapshot из манифеста: вместо входа
// через kubernetes готовый токен той же политики, вместо тома — /tmp.
func snapshotScript(t *testing.T, token string) string {
	t.Helper()
	script := testkit.OpenBaoManifestSnapshotScript(t)
	login := regexp.MustCompile(`(?m)^BAO_TOKEN=.*auth/kubernetes/login.*$`)
	require.Regexp(t, login, script)
	script = login.ReplaceAllLiteralString(script, "BAO_TOKEN="+token)
	require.Contains(t, script, "/work/")
	return strings.ReplaceAll(script, "/work/", "/tmp/")
}

// TC-KEYS-04. Манифест: задание снимка, попавшее через Service на ведомый,
// снимает снимок с главного узла, и из снимка хранилище восстанавливается.
// Снимок без поиска главного на ведомом не выходит: иначе первая проверка
// не доказывает ничего.
func TestHA_Manifest_Snapshot(t *testing.T) {
	ctx := t.Context()
	c := testkit.NewOpenBaoCluster(t, testkit.OpenBaoManifestHCL(t))
	standby := c.Standbys()[0]
	cfg := c.Keys(t)
	client, err := openbao.New(cfg)
	require.NoError(t, err)
	store := baokeys.New(client.KV(cfg.KeysMount), nil)
	keys, err := crypto.NewTenantKeys(testkit.TestMasterKey, store)
	require.NoError(t, err)
	inSnapshot, afterSnapshot := uuid.New(), uuid.New()
	_, err = keys.Rotate(ctx, inSnapshot)
	require.NoError(t, err)

	code, out, err := c.Shell(ctx, standby, haSnapshotSave)
	require.NoError(t, err)
	require.NotZero(t, code, "снимок с ведомого без поиска главного: %s", out)
	assert.Contains(t, out, "incomplete snapshot")

	code, out, err = c.Shell(ctx, standby, snapshotScript(t, c.SnapshotToken(t)))
	require.NoError(t, err)
	require.Zero(t, code, "задание снимка: %s", out)

	_, err = keys.Rotate(ctx, afterSnapshot)
	require.NoError(t, err)
	code, out, err = c.Shell(ctx, standby, fmt.Sprintf(
		"BAO_ADDR=http://openbao-%d.openbao-internal.platform-services.svc:8200 bao operator raft snapshot restore -force /tmp/openbao.snap",
		c.Leader))
	require.NoError(t, err)
	require.Zero(t, code, "восстановление: %s", out)
	require.Eventually(t, func() bool {
		restored, err := store.Versions(ctx, inSnapshot)
		if err != nil || len(restored) == 0 {
			return false
		}
		later, err := store.Versions(ctx, afterSnapshot)
		return err == nil && len(later) == 0
	}, time.Minute, time.Second)
}

// TC-KEYS-04, контрольный: тест отличает дефект от нормы. Без
// disable_standby_reads манифест воспроизводит дефект R2.1.4 во всех четырёх
// сценариях, отрезанный ведомый отдаёт уничтоженный ключ, а снимок с ведомого
// выходит.
func TestHA_StandbyReads_Control(t *testing.T) {
	hcl := testkit.OpenBaoManifestHCL(t)
	require.Contains(t, hcl, haSwitch)
	hcl = strings.ReplaceAll(hcl, haSwitch, "")

	c := testkit.NewOpenBaoCluster(t, hcl)
	standby := c.Standbys()[0]
	split, truth := haStores(t, c, standby)
	s := measure(t, split, truth, haControlRounds)
	t.Logf("устаревших чтений за %d проходов: %+v", haControlRounds, s)
	assert.Positive(t, s.sealAfterCreate, "первый Seal")
	assert.Positive(t, s.rotateAfterRotate, "ротация подряд")
	assert.Positive(t, s.openAfterDestroy, "Open после уничтожения")
	assert.Positive(t, s.leakedVersion, "Destroy после ротации")

	iso := isolate(t, c, standby)
	body, ok, err := c.LocalGet(t.Context(), standby, iso.token, iso.destroyed)
	require.NoError(t, err)
	require.True(t, ok, "отрезанный ведомый с чтением с реплики не ответил")
	assert.Contains(t, body, "wrapped")

	// Ведомый с чтением с реплики снимает снимок сам: перенаправление — цена
	// параметра, из-за него задание ищет главный узел.
	code, out, err := c.Shell(t.Context(), c.Standbys()[1], haSnapshotSave)
	require.NoError(t, err)
	assert.Zero(t, code, "снимок с ведомого без параметра: %s", out)
}
