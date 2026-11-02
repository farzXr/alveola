package grpcclient_test

import (
	"context"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "alveola/gen/alveola/notifications/v1"
	"alveola/internal/notification/adapter/grpcclient"
	"alveola/internal/notification/adapter/grpcin"
	"alveola/internal/notification/domain"
	"alveola/internal/notification/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

// fill заполняет значение порта целиком: нулевое поле после сквозного
// вызова значит, что поле порта потеряно в преобразовании. Перечисления —
// значением, которое отображается в контракт.
func fill(t *testing.T, v reflect.Value) {
	t.Helper()
	switch x := v.Addr().Interface().(type) {
	case *uuid.UUID:
		*x = uuid.New()
		return
	case *time.Time:
		*x = time.Date(2026, 11, 2, 10, 30, 0, 123456000, time.UTC)
		return
	case *port.Channel:
		*x = port.ChannelPush
		return
	case *port.PushProvider:
		*x = port.PushRuStore
		return
	case *port.VerificationStatus:
		*x = port.VerificationVerified
		return
	case *port.DeliveryStatus:
		*x = domain.StatusSuppressed
		return
	case *port.SuppressionReason:
		*x = domain.SuppressedDNDWindow
		return
	}
	switch v.Kind() { //nolint:exhaustive // заполняются виды, встречающиеся в запросах порта
	case reflect.String:
		v.SetString("значение")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		fill(t, v.Index(0))
		fill(t, v.Index(1))
	case reflect.Struct:
		for i := range v.NumField() {
			fill(t, v.Field(i))
		}
	default:
		t.Fatalf("нет заполнения для %s", v.Type())
	}
}

func filled[T any](t *testing.T) T {
	t.Helper()
	var out T
	fill(t, reflect.ValueOf(&out).Elem())
	return out
}

// echo — порт, запоминающий запрос и отвечающий заполненным ответом.
type echo struct {
	t    *testing.T
	last any
	err  error
}

func respond[Req, Resp any](e *echo, r Req) (Resp, error) {
	e.last = r
	var zero Resp
	if e.err != nil {
		return zero, e.err
	}
	return filled[Resp](e.t), nil
}

func (e *echo) AddContactChannel(_ context.Context, r port.AddContactChannelRequest) (port.AddContactChannelResponse, error) {
	return respond[port.AddContactChannelRequest, port.AddContactChannelResponse](e, r)
}

func (e *echo) VerifyContactChannel(_ context.Context, r port.VerifyContactChannelRequest) (port.VerifyContactChannelResponse, error) {
	return respond[port.VerifyContactChannelRequest, port.VerifyContactChannelResponse](e, r)
}

func (e *echo) GetPushConfig(_ context.Context, r port.GetPushConfigRequest) (port.GetPushConfigResponse, error) {
	return respond[port.GetPushConfigRequest, port.GetPushConfigResponse](e, r)
}

func (e *echo) ListContactChannels(_ context.Context, r port.ListContactChannelsRequest) (port.ListContactChannelsResponse, error) {
	return respond[port.ListContactChannelsRequest, port.ListContactChannelsResponse](e, r)
}

func (e *echo) RemoveContactChannel(_ context.Context, r port.RemoveContactChannelRequest) (port.RemoveContactChannelResponse, error) {
	return respond[port.RemoveContactChannelRequest, port.RemoveContactChannelResponse](e, r)
}

func (e *echo) GetNotificationLog(_ context.Context, r port.GetNotificationLogRequest) (port.GetNotificationLogResponse, error) {
	return respond[port.GetNotificationLogRequest, port.GetNotificationLogResponse](e, r)
}

func (e *echo) PurgeTenantData(_ context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return respond[port.PurgeTenantDataRequest, port.PurgeTenantDataResponse](e, r)
}

func (e *echo) PurgeUserData(_ context.Context, r port.PurgeUserDataRequest) (port.PurgeUserDataResponse, error) {
	return respond[port.PurgeUserDataRequest, port.PurgeUserDataResponse](e, r)
}

func (e *echo) GetChannelPreferences(_ context.Context, r port.GetChannelPreferencesRequest) (port.GetChannelPreferencesResponse, error) {
	return respond[port.GetChannelPreferencesRequest, port.GetChannelPreferencesResponse](e, r)
}

func (e *echo) SetChannelPreferences(_ context.Context, r port.SetChannelPreferencesRequest) (port.SetChannelPreferencesResponse, error) {
	return respond[port.SetChannelPreferencesRequest, port.SetChannelPreferencesResponse](e, r)
}

func (e *echo) GetPushPolicy(_ context.Context, r port.GetPushPolicyRequest) (port.GetPushPolicyResponse, error) {
	return respond[port.GetPushPolicyRequest, port.GetPushPolicyResponse](e, r)
}

func (e *echo) SetPushPolicy(_ context.Context, r port.SetPushPolicyRequest) (port.SetPushPolicyResponse, error) {
	return respond[port.SetPushPolicyRequest, port.SetPushPolicyResponse](e, r)
}

var _ port.Notifications = (*echo)(nil)

var testCfg = config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}

func dial(t *testing.T, impl port.Notifications) *grpcclient.Client {
	t.Helper()
	c, _ := dialAddr(t, impl)
	return c
}

func dialAddr(t *testing.T, impl port.Notifications) (*grpcclient.Client, string) {
	t.Helper()
	s := grpcx.NewServer(testCfg, slog.New(slog.DiscardHandler))
	grpcin.New(impl).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	c, closeConn, err := grpcclient.Dial(s.Addr(), testCfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c, s.Addr()
}

func check[Req, Resp any](t *testing.T, e *echo, call func(context.Context, Req) (Resp, error)) {
	t.Helper()
	req := filled[Req](t)
	want := filled[Resp](t)
	got, err := call(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, req, e.last, "запрос порта после сквозного вызова")
	// Идентификаторы случайны: сравниваются форма и заполненность.
	assertSameShape(t, reflect.ValueOf(want), reflect.ValueOf(got), reflect.TypeOf(want).Name())
}

// assertSameShape — ни одно заполненное поле ответа не пропало.
func assertSameShape(t *testing.T, want, got reflect.Value, path string) {
	t.Helper()
	if _, isID := want.Interface().(uuid.UUID); isID {
		assert.NotEqual(t, uuid.Nil, got.Interface(), path)
		return
	}
	if _, isTime := want.Interface().(time.Time); isTime {
		assert.True(t, want.Interface().(time.Time).Equal(got.Interface().(time.Time)), path) //nolint:errcheck // тип проверен выше
		return
	}
	switch want.Kind() { //nolint:exhaustive // прочие виды сравниваются значением в ветке default
	case reflect.Struct:
		for i := range want.NumField() {
			assertSameShape(t, want.Field(i), got.Field(i), path+"."+want.Type().Field(i).Name)
		}
	case reflect.Pointer:
		require.False(t, got.IsNil(), path)
		assertSameShape(t, want.Elem(), got.Elem(), path)
	case reflect.Slice:
		require.Equal(t, want.Len(), got.Len(), path)
		for i := range want.Len() {
			assertSameShape(t, want.Index(i), got.Index(i), path)
		}
	default:
		assert.Equal(t, want.Interface(), got.Interface(), path)
	}
}

// Все методы порта: сквозной вызов не теряет ни одного поля запроса и
// ответа. Новое поле порта без преобразования роняет этот тест.
func TestRoundTrip_AllPortMethods(t *testing.T) {
	t.Parallel()
	e := &echo{t: t}
	c := dial(t, e)
	check(t, e, c.AddContactChannel)
	check(t, e, c.VerifyContactChannel)
	check(t, e, c.ListContactChannels)
	check(t, e, c.RemoveContactChannel)
	check(t, e, c.GetNotificationLog)
	check(t, e, c.GetChannelPreferences)
	check(t, e, c.SetChannelPreferences)
	check(t, e, c.GetPushPolicy)
	check(t, e, c.SetPushPolicy)
	check(t, e, c.PurgeTenantData)
	check(t, e, c.PurgeUserData)
}

// Пустой ответ порта остаётся пустым перечнем, а не nil: Gateway отдаёт
// его клиенту как [] (в процессе порт отвечал так же).
func TestRoundTrip_EmptyListsAreNotNil(t *testing.T) {
	t.Parallel()
	c := dial(t, empty{echo: &echo{t: t}})
	list, err := c.ListContactChannels(t.Context(), filled[port.ListContactChannelsRequest](t))
	require.NoError(t, err)
	assert.NotNil(t, list.Channels)
	log, err := c.GetNotificationLog(t.Context(), filled[port.GetNotificationLogRequest](t))
	require.NoError(t, err)
	assert.NotNil(t, log.Deliveries)
	prefs, err := c.GetChannelPreferences(t.Context(), filled[port.GetChannelPreferencesRequest](t))
	require.NoError(t, err)
	assert.NotNil(t, prefs.Preferences.Channels)
}

type empty struct{ *echo }

func (empty) ListContactChannels(context.Context, port.ListContactChannelsRequest) (port.ListContactChannelsResponse, error) {
	return port.ListContactChannelsResponse{Channels: []port.ContactChannel{}}, nil
}

func (empty) GetNotificationLog(context.Context, port.GetNotificationLogRequest) (port.GetNotificationLogResponse, error) {
	return port.GetNotificationLogResponse{Deliveries: []port.NotificationDelivery{}}, nil
}

func (empty) GetChannelPreferences(context.Context, port.GetChannelPreferencesRequest) (port.GetChannelPreferencesResponse, error) {
	return port.GetChannelPreferencesResponse{Preferences: port.ChannelPreferences{Channels: []port.Channel{}}}, nil
}

// Пустой фильтр площадок остаётся nil: модуль читает его как «все
// площадки», а не «ни одной».
func TestRoundTrip_NoSiteFilterStaysNil(t *testing.T) {
	t.Parallel()
	e := &echo{t: t}
	c := dial(t, e)
	req := filled[port.GetNotificationLogRequest](t)
	req.SiteFilter = port.SiteFilter{}
	_, err := c.GetNotificationLog(t.Context(), req)
	require.NoError(t, err)
	assert.Nil(t, e.last.(port.GetNotificationLogRequest).SiteFilter.SiteIDs) //nolint:errcheck // панику теста даст несовпадение типа
}

// Ошибка порта доходит до вызывающего тем же видом: Gateway отображает
// её в тот же ответ, что и при вызове в процессе.
func TestRoundTrip_ErrorKind(t *testing.T) {
	t.Parallel()
	e := &echo{t: t, err: apperr.InvalidInput(apperr.Violation{Pointer: "/address", Detail: "неверный", Code: "format"})}
	c := dial(t, e)
	_, err := c.AddContactChannel(t.Context(), filled[port.AddContactChannelRequest](t))
	assert.Equal(t, apperr.Invalid, apperr.KindOf(err))
	assert.Equal(t, "/address", apperr.ViolationsOf(err)[0].Pointer)
}

// Прямой вызов контракта с заголовком одной организации и телом другой
// отвергается: тело не может обойти заголовок.
func TestServer_TenantMismatchRejected(t *testing.T) {
	t.Parallel()
	e := &echo{t: t}
	_, addr := dialAddr(t, e)
	conn, err := grpcx.Dial(addr, testCfg, v1.NotificationsService_ServiceDesc.ServiceName)
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close()) }()
	_, err = v1.NewNotificationsServiceClient(conn).GetPushPolicy(grpcx.WithTenant(t.Context(), uuid.New()),
		&v1.GetPushPolicyRequest{TenantId: uuid.NewString()})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err))
	assert.Nil(t, e.last, "порт не вызван")
}
