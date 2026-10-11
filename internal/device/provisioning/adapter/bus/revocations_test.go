package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/provisioning/adapter/bus"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/msgbus"
)

type fakeProvisioning struct {
	port.DeviceProvisioning
	got []port.RevokeCertificateRequest
	err error
}

func (f *fakeProvisioning) RevokeCertificate(_ context.Context, req port.RevokeCertificateRequest) (port.RevokeCertificateResponse, error) {
	f.got = append(f.got, req)
	return port.RevokeCertificateResponse{}, f.err
}

func event(t *testing.T, ev deviceport.DeviceBindingChanged) msgbus.Event {
	t.Helper()
	b, err := json.Marshal(ev)
	require.NoError(t, err)
	return msgbus.Event{Topic: deviceport.TopicDeviceBindingChanged, Type: deviceport.EventTypeDeviceBindingChanged, Payload: b}
}

// Отвязка — отзыв UNBOUND, принудительная перепривязка — REBOUND; прочие
// смены и события без признака отзыва сертификат не трогают; отказ
// отзыва возвращается шине (повтор).
func TestRevocations_Handle(t *testing.T) {
	id := uuid.New()
	cases := []struct {
		kind    deviceport.BindingChangeKind
		revoked bool
		want    string
	}{
		{deviceport.BindingUnbound, true, "UNBOUND"},
		{deviceport.BindingForceRebound, true, "REBOUND"},
		{deviceport.BindingUnbound, false, ""},
		{deviceport.BindingBound, false, ""},
		{deviceport.BindingSiteChanged, true, ""},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			f := &fakeProvisioning{}
			r := bus.NewRevocations(f)
			require.NoError(t, r.Handle(t.Context(), event(t, deviceport.DeviceBindingChanged{
				DeviceID: id, ChangeKind: tc.kind, CertificateRevoked: tc.revoked})))
			if tc.want == "" {
				assert.Empty(t, f.got)
				return
			}
			assert.Equal(t, []port.RevokeCertificateRequest{{DeviceID: id, Reason: tc.want}}, f.got)
		})
	}

	f := &fakeProvisioning{err: errors.New("центр недоступен")}
	err := bus.NewRevocations(f).Handle(t.Context(), event(t, deviceport.DeviceBindingChanged{
		DeviceID: id, ChangeKind: deviceport.BindingUnbound, CertificateRevoked: true}))
	require.Error(t, err, "ошибка — повтор доставки шиной")

	s := bus.NewRevocations(f).Subscription()
	assert.Equal(t, deviceport.TopicDeviceBindingChanged, s.Topic)
	assert.Equal(t, "provisioning.revocations", s.Consumer)
	require.NoError(t, s.Validate())
}
