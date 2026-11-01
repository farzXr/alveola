package emqx

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/testkit"
)

// imageRef — emqx/emqx:<версия>@sha256:<digest> (решение ОВ-8, R2.0.3).
var imageRef = regexp.MustCompile(`emqx/emqx:(5\.(\d+)\.\d+)(@sha256:[0-9a-f]{64})?`)

// manifests читает документы YAML файла по порядку.
func manifests(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path) // #nosec G304 -- путь — константа теста
	require.NoError(t, err)
	var out []map[string]any
	for doc := range strings.SplitSeq(string(raw), "\n---") {
		m, err := yaml.Parser().Unmarshal([]byte(doc))
		require.NoError(t, err)
		if len(m) > 0 {
			out = append(out, m)
		}
	}
	return out
}

// field — поле объекта манифеста; отсутствие или другой тип — нулевое
// значение, сверка ниже его отвергнет.
func field[T any](m map[string]any, key string) T {
	v, _ := m[key].(T) //nolint:errcheck // см. выше
	return v
}

// first — первый элемент списка манифеста.
func first(items []any) map[string]any {
	if len(items) == 0 {
		return nil
	}
	m, _ := items[0].(map[string]any) //nolint:errcheck // не объект — пустой, сверка его отвергнет
	return m
}

func kind(t *testing.T, docs []map[string]any, name string) map[string]any {
	t.Helper()
	for _, d := range docs {
		if d["kind"] == name {
			return d
		}
	}
	require.Failf(t, "нет ресурса", "kind %s", name)
	return nil
}

// Образ брокера один и тот же в манифесте кластера, compose и тестах, по digest
// и из ветки 5.8: 5.9 — лицензия BSL, разрешённая сборка заканчивается 5.8.9
// (решение ОВ-8, R2.0.3). Версия в манифесте, не сверенная ни с чем, разошлась
// бы с проверенной тестами.
func TestManifest_ImageIsPinnedEverywhere(t *testing.T) {
	m := imageRef.FindStringSubmatch(testkit.EMQXImage)
	require.NotNil(t, m)
	assert.Equal(t, testkit.EMQXVersion, m[1])
	assert.Equal(t, "8", m[2], "ветка 5.9 и старше — не Apache 2.0")
	assert.NotEmpty(t, m[3], "образ закреплён по digest")
	for _, f := range []string{"../staging/emqx.yaml", "../compose/docker-compose.yml"} {
		raw, err := os.ReadFile(filepath.FromSlash(f))
		require.NoError(t, err)
		got := imageRef.FindAllString(string(raw), -1)
		require.NotEmpty(t, got, f)
		for _, ref := range got {
			assert.Equal(t, testkit.EMQXImage, ref, f)
		}
	}
}

// Кластер staging и prod: три узла, разнесённые по зонам (R2.1.1), с
// обнаружением по DNS, ресурсами из 12-deployment-plan.md, раздел 3.3 и
// бюджетом, при котором плановая эвакуация не оставляет меньше двух узлов.
func TestManifest_ThreeNodeCluster(t *testing.T) {
	docs := manifests(t, filepath.FromSlash("../staging/emqx.yaml"))
	spec := field[map[string]any](kind(t, docs, "StatefulSet"), "spec")
	assert.EqualValues(t, 3, spec["replicas"])
	assert.Equal(t, "Parallel", spec["podManagementPolicy"], "узлы ждут друг друга при первом сборе кластера")

	pod := field[map[string]any](field[map[string]any](spec, "template"), "spec")
	spread := first(field[[]any](pod, "topologySpreadConstraints"))
	assert.Equal(t, "topology.kubernetes.io/zone", spread["topologyKey"])

	c := first(field[[]any](pod, "containers"))
	env := map[string]string{}
	for _, e := range field[[]any](c, "env") {
		kv, _ := e.(map[string]any) //nolint:errcheck // не объект — пустая запись
		if v, ok := kv["value"].(string); ok {
			env[field[string](kv, "name")] = v
		}
	}
	assert.Equal(t, "dns", env["EMQX_CLUSTER__DISCOVERY_STRATEGY"])
	assert.Equal(t, "srv", env["EMQX_CLUSTER__DNS__RECORD_TYPE"])
	assert.Contains(t, env["EMQX_NODE__NAME"], "$(POD_NAME).emqx-headless.", "имя узла совпадает с записью SRV")

	res := field[map[string]any](c, "resources")
	assert.Equal(t, map[string]any{"cpu": "1", "memory": "2Gi"}, res["requests"])
	assert.Equal(t, map[string]any{"cpu": "2", "memory": "4Gi"}, res["limits"])

	assert.EqualValues(t, 2, field[map[string]any](kind(t, docs, "PodDisruptionBudget"), "spec")["minAvailable"])
}
