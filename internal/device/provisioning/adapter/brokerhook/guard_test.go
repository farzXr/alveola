package brokerhook_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/provisioning/adapter/brokerhook"
	"alveola/internal/device/provisioning/port"
)

type fakeProvisioning struct {
	port.DeviceProvisioning
	res   port.CertificateInUseResponse
	err   error
	calls []port.CertificateInUseRequest
}

func (f *fakeProvisioning) CertificateInUse(_ context.Context, req port.CertificateInUseRequest) (port.CertificateInUseResponse, error) {
	f.calls = append(f.calls, req)
	return f.res, f.err
}

// next — hook конвейера приёма: отвечает ignore и запоминает тело.
type next struct{ body string }

func (n *next) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body) //nolint:errcheck // тест
	n.body = string(b)
	_, _ = w.Write([]byte(`{"result":"ignore"}`)) //nolint:errcheck // тест
}

func call(t *testing.T, h http.Handler, body string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/broker/authz", strings.NewReader(body)))
	return strings.TrimSpace(rec.Body.String())
}

// Сертификат сессии (username = MD5): недействительный — deny сразу;
// действующий и неизвестный реестру — решает hook конвейера с тем же
// телом; учётная запись сервиса и отказ реестра — тоже он.
func TestGuard(t *testing.T) {
	id := uuid.New()
	md5 := "0123456789abcdef0123456789abcdef"
	body := `{"clientid":"` + id.String() + `","username":"` + md5 + `","topic":"devices/` + id.String() + `/heartbeat","action":"publish"}`
	logger := slog.New(slog.DiscardHandler)

	for name, c := range map[string]struct {
		res  port.CertificateInUseResponse
		err  error
		want string
	}{
		"отозван":           {port.CertificateInUseResponse{Known: true, Allowed: false, State: "REVOKED"}, nil, `{"result":"deny"}`},
		"действует":         {port.CertificateInUseResponse{Known: true, Allowed: true, State: "ACTIVE"}, nil, `{"result":"ignore"}`},
		"неизвестен":        {port.CertificateInUseResponse{}, nil, `{"result":"ignore"}`},
		"реестр недоступен": {port.CertificateInUseResponse{}, errors.New("база недоступна"), `{"result":"ignore"}`},
	} {
		t.Run(name, func(t *testing.T) {
			p := &fakeProvisioning{res: c.res, err: c.err}
			n := &next{}
			assert.Equal(t, c.want, call(t, brokerhook.Guard(p, n, logger), body))
			require.Len(t, p.calls, 1)
			assert.Equal(t, port.CertificateInUseRequest{DeviceID: id, CertificateMD5: md5}, p.calls[0])
			if c.want == `{"result":"ignore"}` {
				assert.Equal(t, body, n.body, "hook конвейера получает то же тело")
			}
		})
	}

	p := &fakeProvisioning{}
	n := &next{}
	service := `{"clientid":"alveola-ingestion-1","username":"alveola-ingestion","topic":"devices/+/telemetry","action":"subscribe"}`
	assert.Equal(t, `{"result":"ignore"}`, call(t, brokerhook.Guard(p, n, logger), service))
	assert.Empty(t, p.calls, "учётная запись сервиса — не сертификат")
}
