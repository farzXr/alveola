package brokerauthz_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	devicemocks "alveola/internal/device/identity/port/mocks"
	"alveola/internal/telemetry/ingestion/adapter/brokerauthz"
	"alveola/internal/telemetry/ingestion/app/validate"
)

func newValidator(t *testing.T, registry deviceport.DeviceRegistry) *validate.Validator {
	t.Helper()
	v, err := validate.New(registry, validate.Options{})
	require.NoError(t, err)
	return v
}

func ask(t *testing.T, h http.Handler, body string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, brokerauthz.Path, strings.NewReader(body)))
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func publish(id string) string {
	return `{"clientid":"` + id + `","username":"` + id + `","topic":"devices/` + id + `/telemetry","action":"publish"}`
}

// Штатные состояния — запрет брокеру; привязанное и неизвестное
// устройство — ignore (решает файловый ACL, неизвестное доходит до
// очереди неразобранных).
func TestDecide_ByResolution(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		resp deviceport.ResolveDeviceResponse
		want string
	}{
		"привязано":                  {deviceport.ResolveDeviceResponse{Valid: true, TenantID: uuid.New()}, brokerauthz.ResultIgnore},
		"не привязано":               {deviceport.ResolveDeviceResponse{Failure: deviceport.FailureDeviceUnbound}, brokerauthz.ResultDeny},
		"заблокировано":              {deviceport.ResolveDeviceResponse{Failure: deviceport.FailureDeviceBlocked}, brokerauthz.ResultDeny},
		"организация приостановлена": {deviceport.ResolveDeviceResponse{Failure: deviceport.FailureTenantSuspended}, brokerauthz.ResultDeny},
		"организация заблокирована":  {deviceport.ResolveDeviceResponse{Failure: deviceport.FailureTenantBlocked}, brokerauthz.ResultDeny},
		"неизвестно":                 {deviceport.ResolveDeviceResponse{Failure: deviceport.FailureDeviceUnknown}, brokerauthz.ResultIgnore},
	} {
		registry := devicemocks.NewDeviceRegistry(t)
		id := uuid.New()
		registry.EXPECT().ResolveDevice(mock.Anything, deviceport.ResolveDeviceRequest{DeviceID: id}).Return(c.resp, nil).Once()
		h, err := brokerauthz.New(newValidator(t, registry), nil, nil)
		require.NoError(t, err)
		code, body := ask(t, h, publish(id.String()))
		assert.Equal(t, http.StatusOK, code, name)
		assert.JSONEq(t, `{"result":"`+c.want+`"}`, body, name)
	}
}

// Подписки, признаки живости, чужие топики и не-UUID решает файловый ACL
// и конвейер: реестр не спрашивается вовсе.
func TestDecide_OutOfScope(t *testing.T) {
	t.Parallel()
	registry := devicemocks.NewDeviceRegistry(t)
	h, err := brokerauthz.New(newValidator(t, registry), nil, nil)
	require.NoError(t, err)
	id, other := uuid.NewString(), uuid.NewString()
	for name, body := range map[string]string{
		"подписка":       `{"clientid":"` + id + `","topic":"devices/` + id + `/commands","action":"subscribe"}`,
		"признак":        `{"clientid":"` + id + `","topic":"devices/` + id + `/heartbeat","action":"publish"}`,
		"чужой топик":    `{"clientid":"` + id + `","topic":"devices/` + other + `/telemetry","action":"publish"}`,
		"сервис":         `{"clientid":"alveola-ingestion-1","username":"alveola-ingestion","topic":"devices/+/telemetry","action":"subscribe"}`,
		"не UUID":        publish("device-1"),
		"пустой клиент":  `{"clientid":"","topic":"devices//telemetry","action":"publish"}`,
		"лишние символы": publish(id + "/x"),
	} {
		code, resp := ask(t, h, body)
		assert.Equal(t, http.StatusOK, code, name)
		assert.JSONEq(t, `{"result":"ignore"}`, resp, name)
	}
}

// Недоступный реестр — ignore: решение остаётся за конвейером с его
// повтором (06, раздел 3.8), брокер приём не останавливает.
func TestDecide_RegistryUnavailable(t *testing.T) {
	t.Parallel()
	registry := devicemocks.NewDeviceRegistry(t)
	registry.EXPECT().ResolveDevice(mock.Anything, mock.Anything).
		Return(deviceport.ResolveDeviceResponse{}, errors.New("нет соединения")).Once()
	h, err := brokerauthz.New(newValidator(t, registry), nil, nil)
	require.NoError(t, err)
	code, body := ask(t, h, publish(uuid.NewString()))
	assert.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, `{"result":"ignore"}`, body)
}

// Неразбираемое или слишком большое тело — 400 (брокер трактует как
// ignore и пишет в свой журнал).
func TestDecide_BadRequest(t *testing.T) {
	t.Parallel()
	h, err := brokerauthz.New(newValidator(t, devicemocks.NewDeviceRegistry(t)), nil, nil)
	require.NoError(t, err)
	for name, body := range map[string]string{
		"не JSON": "clientid=x",
		"большое": `{"clientid":"` + strings.Repeat("x", 5000) + `"}`,
	} {
		code, _ := ask(t, h, body)
		assert.Equal(t, http.StatusBadRequest, code, name)
	}
}

// Отмена запроса брокером (тайм-аут) не превращается в запрет.
func TestDecide_Cancelled(t *testing.T) {
	t.Parallel()
	registry := devicemocks.NewDeviceRegistry(t)
	registry.EXPECT().ResolveDevice(mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, _ deviceport.ResolveDeviceRequest) (deviceport.ResolveDeviceResponse, error) {
			<-ctx.Done()
			return deviceport.ResolveDeviceResponse{}, ctx.Err()
		}).Once()
	h, err := brokerauthz.New(newValidator(t, registry), nil, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, brokerauthz.Path,
		strings.NewReader(publish(uuid.NewString()))))
	assert.JSONEq(t, `{"result":"ignore"}`, rec.Body.String())
}
