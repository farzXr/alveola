package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	hamba "github.com/hamba/avro/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	adminport "alveola/internal/admin/port"
	identityport "alveola/internal/device/identity/port"
	provisioningport "alveola/internal/device/provisioning/port"
	runtimeport "alveola/internal/device/runtime/port"
	monitoringport "alveola/internal/monitoring/port"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/schemareg"
	ingestionport "alveola/internal/telemetry/ingestion/port"
	tenantport "alveola/internal/tenant/port"
)

// externalTopics — топики со схемой в 06, которые пишет не код
// приложения: telemetry.raw и device.heartbeat — Kafka Connect (R2.2.5),
// device.presence — EMQX (06-data-contracts.md, раздел 3).
var externalTopics = map[string]bool{
	"telemetry.raw.v1":    true,
	"device.heartbeat.v1": true,
	"device.presence.v1":  true,
}

// producedEvents — типы событий, которые публикует код, по топикам: тело
// каждого (нулевое значение и с заполненными необязательными полями)
// обязано проходить Avro-схему топика, иначе в кластере (тело — Avro,
// R2.2.3) outbox производителя встал бы на первом таком событии.
func producedEvents() map[string][]any {
	user, addr := uuid.New(), "owner@example.org"
	email := notificationport.ChannelKind("EMAIL")
	return map[string][]any{
		ingestionport.TopicTelemetryValidated:          both(ingestionport.TelemetryValidated{}),
		runtimeport.TopicDeviceStatusChanged:           both(runtimeport.DeviceStatusChanged{}),
		runtimeport.TopicDeviceCommandChanged:          both(runtimeport.DeviceCommandChanged{}),
		identityport.TopicDeviceBindingChanged:         both(identityport.DeviceBindingChanged{}),
		provisioningport.TopicDeviceCertificateRevoked: both(provisioningport.DeviceCertificateRevoked{}),
		monitoringport.TopicAlertEvents: append(both(monitoringport.AlertTriggeredEvent{}),
			both(monitoringport.AlertStateChangedEvent{})...),
		monitoringport.TopicRulesChanged:      both(monitoringport.RulesChanged{Change: monitoringport.RuleCreated}),
		tenantport.TopicTenantMemberChanged:   both(tenantport.TenantMemberChanged{}),
		tenantport.TopicTenantStatusChanged:   both(tenantport.TenantStatusChanged{}),
		tenantport.TopicUsageThresholdReached: both(tenantport.UsageThresholdReached{}),
		tenantport.TopicDataRequestCreated:    both(tenantport.DataRequestCreated{}),
		adminport.TopicActivityRecorded:       both(adminport.ActivityRecorded{}),
		// Получатель — объединение записей RecipientUser | RecipientAddress
		// (06, раздел 3.7): у структуры поля обоих вариантов, заполняется
		// один.
		notificationport.TopicNotificationRequested: {
			notificationport.NotificationRequested{Recipient: notificationport.Recipient{UserID: &user}},
			notificationport.NotificationRequested{Recipient: notificationport.Recipient{Channel: &email, Address: &addr},
				Params: map[string]string{"k": "v"}},
		},
	}
}

func TestEventBodiesMatchAvroSchemas(t *testing.T) {
	t.Parallel()
	catalog, err := avro.Embedded()
	require.NoError(t, err)
	events := producedEvents()
	for _, topic := range catalog.Topics() {
		if strings.Contains(topic, ".dlq.") {
			continue // тело очереди — конверт шины (msgbus/kafka, TestEnvelope_AvroRoundTrip)
		}
		_, produced := events[topic]
		assert.True(t, produced || externalTopics[topic], "у топика %s со схемой нет образцов тел и он не внешний", topic)
	}
	for topic, samples := range events {
		schema, ok := catalog.Schema(topic)
		if !assert.True(t, ok, "у топика %s нет схемы в каталоге", topic) {
			continue
		}
		for i, sample := range samples {
			body, err := json.Marshal(sample)
			require.NoError(t, err)
			var v any
			require.NoError(t, json.Unmarshal(body, &v))
			patched, err := json.Marshal(withSymbols(schema.Hamba(), v))
			require.NoError(t, err)
			bin, err := schema.Encode(patched)
			if !assert.NoError(t, err, "%s, образец %d (%T): %s", topic, i, sample, patched) {
				continue
			}
			out, err := avro.Decode(schema, schema, bin)
			require.NoError(t, err)
			var want, got any
			require.NoError(t, json.Unmarshal(patched, &want))
			require.NoError(t, json.Unmarshal(out, &got))
			assert.True(t, sameJSON(want, got), "%s, образец %d: %s → %s", topic, i, patched, out)
		}
	}
}

// Каждый топик, который код публикует или читает (константы Topic… и
// SourceTopic в internal/), имеет Avro-схему: без неё шина с реестром не
// запишет событие (R2.2.3).
func TestTopicConstantsHaveSchemas(t *testing.T) {
	t.Parallel()
	catalog, err := avro.Embedded()
	require.NoError(t, err)
	topics := topicConstants(t, filepath.Join("..", "..", "internal"))
	require.NotEmpty(t, topics)
	for topic, where := range topics {
		_, ok := catalog.Schema(topic)
		assert.True(t, ok, "топик %s (%s) без схемы в 06-data-contracts.md, раздел 3", topic, where)
	}
}

// topicConstants — строковые константы с именем Topic… или …Topic вида
// «<домен>.<сущность>.<событие>.v<N>» в коде (без тестов).
func topicConstants(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			strings.Contains(path, string(filepath.Separator)+"mocks"+string(filepath.Separator)) {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) || !strings.HasPrefix(name.Name, "Topic") && !strings.HasSuffix(name.Name, "Topic") {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					v, err := strconv.Unquote(lit.Value)
					if err == nil && topicName(v) {
						out[v] = path + ":" + name.Name
					}
				}
			}
		}
		return nil
	})
	require.NoError(t, err)
	return out
}

func topicName(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) < 3 {
		return false
	}
	last := parts[len(parts)-1]
	_, err := strconv.Atoi(strings.TrimPrefix(last, "v"))
	return strings.HasPrefix(last, "v") && err == nil
}

// both — нулевое значение типа события и значение с заполненными
// указателями, срезами и map (необязательные поля Avro — не null).
func both(v any) []any {
	filled := reflect.New(reflect.TypeOf(v)).Elem()
	fill(filled)
	return []any{v, filled.Interface()}
}

var marshaler = reflect.TypeFor[json.Marshaler]()

func fill(v reflect.Value) {
	if v.Type().Implements(marshaler) || reflect.PointerTo(v.Type()).Implements(marshaler) {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i))
			}
		}
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0))
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(k)
		fill(e)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Invalid, reflect.Uintptr, reflect.Complex64, reflect.Complex128, reflect.Array,
		reflect.Chan, reflect.Func, reflect.Interface, reflect.UnsafePointer:
		// В типах событий не встречаются: нулевое значение.
	}
}

// withSymbols — значение перечисления образца, которого нет в символах
// схемы (пустая строка нулевого значения, «x» заполненного), заменено
// первым символом после UNKNOWN: образец проверяет состав и типы полей.
// Символы, которые пишет код, проверяет сквозной тест шины Kafka
// (TestServe_KafkaBusEndToEnd) и отказ записи outbox в кластере.
func withSymbols(t hamba.Schema, v any) any {
	if r, ok := t.(*hamba.RefSchema); ok {
		t = r.Schema()
	}
	switch s := t.(type) {
	case *hamba.EnumSchema:
		if str, ok := v.(string); ok {
			for _, sym := range s.Symbols() {
				if sym == str {
					return str
				}
			}
			return s.Symbols()[min(1, len(s.Symbols())-1)]
		}
	case *hamba.RecordSchema:
		obj, ok := v.(map[string]any)
		if !ok {
			return v
		}
		for _, f := range s.Fields() {
			if fv, present := obj[f.Name()]; present {
				obj[f.Name()] = withSymbols(f.Type(), fv)
			}
		}
		return obj
	case *hamba.UnionSchema:
		if v == nil {
			return nil
		}
		obj, isObj := v.(map[string]any)
		for _, u := range s.Types() {
			if r, ok := u.(*hamba.RefSchema); ok {
				u = r.Schema()
			}
			switch b := u.(type) {
			case *hamba.EnumSchema:
				if _, ok := v.(string); ok {
					return withSymbols(b, v)
				}
			case *hamba.RecordSchema:
				if isObj && sameKeys(b, obj) {
					return withSymbols(b, obj)
				}
			}
		}
	case *hamba.ArraySchema:
		if arr, ok := v.([]any); ok {
			for i := range arr {
				arr[i] = withSymbols(s.Items(), arr[i])
			}
		}
	case *hamba.MapSchema:
		if obj, ok := v.(map[string]any); ok {
			for k := range obj {
				obj[k] = withSymbols(s.Values(), obj[k])
			}
		}
	}
	return v
}

func sameKeys(r *hamba.RecordSchema, obj map[string]any) bool {
	known := map[string]bool{}
	for _, f := range r.Fields() {
		known[f.Name()] = true
	}
	for k := range obj {
		if !known[k] {
			return false
		}
	}
	return true
}

// sameJSON — равенство значений JSON, в котором null и пустые массив или
// объект равны: кодек читает nil-срез и nil-map Go как пустые.
func sameJSON(a, b any) bool {
	empty := func(v any) bool {
		switch x := v.(type) {
		case nil:
			return true
		case []any:
			return len(x) == 0
		case map[string]any:
			return len(x) == 0
		}
		return false
	}
	if empty(a) && empty(b) {
		return true
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if w, ok := y[k]; !ok || !sameJSON(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !sameJSON(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

// alveola migrate schemas: реестр без правила FULL_TRANSITIVE — отказ до
// регистрации; отвергнутая реестром схема — ошибка с её топиком, прочие
// регистрируются (перечисляются все отказы, а не первый).
func TestMigrateSchemas(t *testing.T) {
	t.Parallel()
	catalog, err := avro.Embedded()
	require.NoError(t, err)
	registry := func(mode string, rejected string) (*httptest.Server, *atomic.Int32) {
		var registered atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reply := func(status int, text string) {
				w.WriteHeader(status)
				_, err := io.WriteString(w, text)
				assert.NoError(t, err)
			}
			switch {
			case r.URL.Path == "/apis/ccompat/v7/config":
				reply(http.StatusOK, `{"compatibilityLevel":"`+mode+`"}`)
			case strings.HasSuffix(r.URL.Path, "/versions"):
				if strings.Contains(r.URL.Path, "/"+avro.Subject(rejected)+"/") {
					reply(http.StatusConflict, `{"error_code":409,"message":"Incompatible artifact"}`)
					return
				}
				reply(http.StatusOK, `{"id":`+strconv.Itoa(int(registered.Add(1)))+`}`)
			default:
				reply(http.StatusNotFound, `{"error_code":404}`)
			}
		}))
		t.Cleanup(srv.Close)
		return srv, &registered
	}

	err = migrateSchemas(t.Context(), config.Kafka{}, io.Discard)
	require.ErrorContains(t, err, "schema_registry_url")

	srv, registered := registry("BACKWARD", "")
	err = migrateSchemas(t.Context(), config.Kafka{SchemaRegistryURL: srv.URL}, io.Discard)
	require.ErrorContains(t, err, `режим совместимости "BACKWARD"`)
	assert.Zero(t, registered.Load(), "при чужом режиме ничего не регистрируется")

	srv, registered = registry(schemareg.FullTransitive, "alerts.events.v1")
	var out strings.Builder
	err = migrateSchemas(t.Context(), config.Kafka{SchemaRegistryURL: srv.URL}, &out)
	require.ErrorIs(t, err, schemareg.ErrIncompatible)
	assert.ErrorContains(t, err, "alerts.events.v1")
	assert.Equal(t, len(catalog.Topics())-1, int(registered.Load()), "остальные схемы зарегистрированы")
	assert.Equal(t, len(catalog.Topics())-1, strings.Count(out.String(), "schemas: "))
}
