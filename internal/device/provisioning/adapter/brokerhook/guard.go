// Package brokerhook — проверка сертификата сессии в авторизационном hook
// брокера (POST /broker/authz, R0.6.1; R1.1.6).
//
// Брокер называет сертификат сессии в поле username: MD5 сертификата
// (mqtt.peer_cert_as_username = md5, deploy/emqx/emqx.conf). Hook
// приложения проверяет по реестру devices.device_certificates каждую
// публикацию и подписку устройства:
//
//   - сертификат отозван, истёк или выпущен другому устройству — deny
//     (третья линия отзыва после запрета идентификатора клиента и списка
//     отзыва, R1.1.5: кэш решений — 30 с);
//   - сертификат выпущен и ещё не подтверждён — подтверждение
//     (ISSUED → ACTIVE, 10f/00) и конец окна перекрытия прежнего
//     сертификата при ротации (10f/03);
//   - иначе — решение остальных проверок (hook конвейера приёма, ACL).
//
// Сертификата нет в реестре (выпущен до R1.1.6, MD5 не записан) либо
// реестр недоступен — решают остальные проверки: hook отвечает запретом
// только тогда, когда знает, что сертификат недействителен.
package brokerhook

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/google/uuid"

	"alveola/internal/device/provisioning/port"
)

// maxBody — предел тела запроса брокера (как у hook конвейера приёма).
const maxBody = 4 << 10

// md5Hex — имя пользователя-MD5: 32 шестнадцатеричные цифры. У учётных
// записей сервисов на слушателе 1884 имя другое (alveola-ingestion).
var md5Hex = regexp.MustCompile(`^[0-9a-f]{32}$`)

type request struct {
	ClientID string `json:"clientid"`
	Username string `json:"username"`
}

// Guard — проверка сертификата сессии перед hook next: решение «deny»
// отвечается сразу, остальное передаётся next с тем же телом.
func Guard(p port.DeviceProvisioning, next http.Handler, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			http.Error(w, "тело запроса брокера не разбирается", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var req request
		if json.Unmarshal(raw, &req) != nil || !md5Hex.MatchString(req.Username) {
			next.ServeHTTP(w, r)
			return
		}
		id, err := uuid.Parse(req.ClientID)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		res, err := p.CertificateInUse(r.Context(), port.CertificateInUseRequest{DeviceID: id, CertificateMD5: req.Username})
		if err != nil {
			logger.WarnContext(r.Context(), "авторизация брокера: реестр сертификатов недоступен", "device_id", id, "err", err)
			next.ServeHTTP(w, r)
			return
		}
		if res.Known && !res.Allowed {
			logger.WarnContext(r.Context(), "авторизация брокера: сертификат сессии недействителен",
				"device_id", id, "state", res.State)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":"deny"}`)) //nolint:errcheck // ответ брокеру; разрыв он трактует как ignore
			return
		}
		next.ServeHTTP(w, r)
	})
}
