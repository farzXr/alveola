//go:build contract

// Package contract — проверка реализации клиентского API против
// alveola-api.yaml инструментом Schemathesis: шаг 4 конвейера CI
// «Contract tests» (11-cicd-and-environments.md, раздел 2). Запуск —
// make test-contract (нужен Docker).
//
// Gateway поднимается в процессе теста теми же функциями, что в
// приложении (httpin.Register, authn.Middleware, problem.Mapper), порты
// модулей — моки: проверяется соответствие HTTP-ответов контракту, а не
// хранилище (его проверяют интеграционные тесты модулей). Schemathesis
// работает в контейнере и обращается к тесту через туннель
// testcontainers (host.testcontainers.internal).
package contract

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"alveola/internal/gateway/adapter/httpin"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/testkit"
	"alveola/internal/telemetry/aggregation/port"
	"alveola/internal/telemetry/aggregation/port/mocks"
)

// SchemathesisImage — версия закреплена: новая версия Schemathesis
// добавляет проверки, и красный шаг 4 должен означать изменение кода, а
// не инструмента (00-conventions.md, раздел 3.1a).
const SchemathesisImage = "schemathesis/schemathesis:v4.29.0"

// spec — контракт из docs/ (00-conventions.md, раздел 1): копия рядом с
// тестом разошлась бы с оригиналом.
const spec = "docs/phases/phase-b-requirements-and-contracts/api/alveola-api.yaml"

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, parent, dir, "не найден go.mod")
		dir = parent
	}
}

func TestSchemathesis(t *testing.T) {
	root := repoRoot(t)
	idp := testkit.OIDC(t)
	a, err := authn.New(idp.Config())
	require.NoError(t, err)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pw := problem.New(logger)

	tenant := uuid.New()
	agg := mocks.NewTelemetryAggregation(t)
	site := uuid.New()
	agg.EXPECT().GetLatestReadings(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, req port.GetLatestReadingsRequest) (port.GetLatestReadingsResponse, error) {
			at := time.Now().UTC().Truncate(time.Millisecond)
			return port.GetLatestReadingsResponse{Items: []port.LatestReading{
				{DeviceID: uuid.New(), Point: port.RawPoint{ObservedAt: at, CO2PPM: 1200, TemperatureC: 22.5,
					HumidityPct: 41, AQI: 125, AQIDominantMetric: port.MetricCO2PPM, AQIFormulaVersion: 1}},
				{DeviceID: uuid.New(), SiteID: site, Room: "Класс 101", Point: port.RawPoint{ObservedAt: at,
					CO2PPM: 450, TemperatureC: 21, HumidityPct: 45, AQI: 0, AQIDominantMetric: port.MetricUnknown,
					AQIFormulaVersion: 1}},
			}}, nil
		}).Maybe()

	mux := http.NewServeMux()
	httpin.Register(mux, httpin.NewServer(agg), pw, logger, authn.Middleware(a, pw, authn.RealmClient))
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }() //nolint:errcheck // остановка — Close ниже
	t.Cleanup(func() { assert.NoError(t, srv.Close()) })
	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok)
	hostPort := addr.Port

	token := idp.Token(t, uuid.New(), tenant)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	// Контейнер ждёт, а Schemathesis запускается в нём командой exec:
	// туннель к процессу теста (WithHostPortAccess) поднимается ПОСЛЕ
	// старта контейнера, и команда, запущенная при старте, получила бы
	// «connection refused».
	c, err := testcontainers.Run(ctx, SchemathesisImage,
		testcontainers.WithHostPortAccess(hostPort),
		testcontainers.WithEntrypoint("sleep", "600"),
		testcontainers.WithFiles(
			testcontainers.ContainerFile{HostFilePath: filepath.Join(root, spec), ContainerFilePath: "/spec/alveola-api.yaml", FileMode: 0o644},
			testcontainers.ContainerFile{HostFilePath: filepath.Join(root, "test/contract/schemathesis.toml"), ContainerFilePath: "/spec/schemathesis.toml", FileMode: 0o644},
		),
	)
	if c != nil {
		t.Cleanup(func() { assert.NoError(t, testcontainers.TerminateContainer(c)) })
	}
	require.NoError(t, err)

	// Два прохода. Корректные по схеме запросы (positive) — со всеми
	// проверками. Неверные (negative) — без status_code_conformance: у
	// getLatestReadings в контракте нет ответа 400, и отказ на
	// неразбираемый параметр (400 bad-request — ответ BadRequest каталога
	// контракта) Schemathesis считал бы «незадокументированным кодом».
	// Это дефект контракта, а не реализации: передан в R0.10.6; когда
	// '400' появится у операции, второй проход станет таким же, как
	// первый. Остальные проверки негативного прохода (отказ 4xx, а не
	// 2xx/5xx; тип содержимого; схема тела ответа) действуют.
	passes := map[string][]string{
		"positive": {"--mode", "positive"},
		"negative": {"--mode", "negative", "--exclude-checks", "status_code_conformance"},
	}
	for _, name := range []string{"positive", "negative"} {
		cmd := append([]string{
			"env", "ALVEOLA_CONTRACT_ORG_ID=" + tenant.String(),
			"schemathesis", "--no-color", "--config-file", "/spec/schemathesis.toml",
			"run", "/spec/alveola-api.yaml",
			"--url", "http://" + testcontainers.HostInternal + ":" + strconv.Itoa(hostPort) + httpin.BaseURL,
			"--include-operation-id", "getLatestReadings",
			"--header", "Authorization: Bearer " + token,
			"--max-examples", "50",
		}, passes[name]...)
		code, r, err := c.Exec(ctx, cmd, tcexec.Multiplexed())
		require.NoError(t, err)
		out, err := io.ReadAll(r)
		require.NoError(t, err)
		t.Logf("проход %s:\n%s", name, strings.TrimSpace(string(out)))
		require.Equal(t, 0, code, "проход %s: Schemathesis нашёл расхождения с контрактом (вывод выше)", name)
		assert.Contains(t, string(out), "Tested: 1", name)
	}
}
