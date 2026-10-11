package httpin

import (
	"context"
	"crypto/md5" // #nosec G501 -- CertificateMD5: имя сертификата в реестре (как у брокера), не защита
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"alveola/api"
	"alveola/internal/device/provisioning/app/ota"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/ratelimit"
)

// Маршруты обновления прошивки (alveola-api.yaml, сервер device; R1.2.1).
const (
	FirmwareCheckPattern  = http.MethodGet + " " + BaseURL + "/devices/firmware/update"
	FirmwareImagePattern  = http.MethodGet + " " + BaseURL + "/devices/firmware/{releaseId}/image"
	FirmwareReportPattern = http.MethodPost + " " + BaseURL + "/devices/firmware/report"
)

// FirmwarePerDevice — предел запросов обновления прошивки на устройство:
// штатно — проверка раз в несколько часов и после подключения, одна
// загрузка и один отчёт на выпуск. Прошивка в цикле иначе скачивала бы
// образ (3 МБ) без остановки.
var FirmwarePerDevice = ratelimit.Limit{Max: 60, Window: time.Hour}

// Firmware — сервер OTA модуля (app/ota.Service).
type Firmware interface {
	Check(ctx context.Context, deviceID uuid.UUID, current string) (ota.Offer, bool, error)
	Image(ctx context.Context, deviceID, releaseID uuid.UUID) (io.ReadCloser, domain.Release, error)
	Report(ctx context.Context, deviceID, releaseID uuid.UUID, outcome domain.Outcome, reason string) error
}

// maxReportBody — тело отчёта: идентификатор, результат и причина до 200
// символов.
const maxReportBody = 4 << 10

var (
	errDeviceCertificate = errors.New("httpin: операционный сертификат отозван, истёк или чужой")
	errCurrentVersion    = errors.New("httpin: currentVersion обязателен, не длиннее 64 символов")
	errReleaseID         = errors.New("httpin: releaseId — не UUID")
	errReportBody        = errors.New("httpin: тело отчёта не разбирается")
	errFirmwareOff       = errors.New("httpin: обновление прошивки выключено (firmware.bucket)")
)

type deviceKey struct{}

// operational — устройство запроса по операционному сертификату
// соединения (после requireChain(ChainOperational)): CN — device_id, а
// сертификат действует по реестру (CertificateInUse по MD5, как у hook
// брокера, R1.1.6). Отозванный сертификат при действующей цепочке TLS —
// 401: точка входа проверяет статус отзыва по реестру (FR-17b).
// Сертификат вне реестра MD5 (выпущен до R1.1.6) пропускается — решает
// цепочка, как у брокера.
func (s *server) operational(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := PeerFromContext(r.Context())
		id, err := uuid.Parse(p.Certificate.Subject.CommonName)
		if err != nil {
			s.opts.Problems.Write(w, r, apperr.Wrap(apperr.Unauthenticated, errRotateIdentity))
			return
		}
		sum := md5.Sum(p.Certificate.Raw) // #nosec G401 -- имя сертификата в реестре, а не защита (см. выше)
		res, err := s.opts.Provisioning.CertificateInUse(r.Context(), port.CertificateInUseRequest{
			DeviceID: id, CertificateMD5: hex.EncodeToString(sum[:]),
		})
		if err != nil {
			s.opts.Problems.Write(w, r, err)
			return
		}
		if res.Known && !res.Allowed {
			s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: сертификат не действует",
				"device_id", id, "state", res.State)
			s.opts.Problems.Write(w, r, apperr.Wrap(apperr.Unauthenticated, errDeviceCertificate))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey{}, id)))
	})
}

func deviceFromContext(ctx context.Context) uuid.UUID {
	if id, ok := ctx.Value(deviceKey{}).(uuid.UUID); ok {
		return id
	}
	return uuid.Nil
}

// limitFirmware — предел запросов обновления на устройство; недоступность
// Redis запрос не останавливает (13a, раздел 11.5).
func (s *server) limitFirmware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.opts.Limiter == nil {
			next.ServeHTTP(w, r)
			return
		}
		id := deviceFromContext(r.Context())
		d, err := s.opts.Limiter.Take(r.Context(), ratelimit.Key{Name: "firmware:device:" + id.String(), Limit: FirmwarePerDevice})
		switch {
		case err != nil:
			s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: ограничение частоты недоступно", "err", err)
		case !d.Allowed:
			s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: превышена частота запросов прошивки", "device_id", id)
			s.opts.Problems.Write(w, r, apperr.Limited(apperr.RateLimit{
				Limit: d.Limit, Remaining: d.Remaining, ResetAt: d.ResetAt, RetryAfter: d.RetryAfter,
			}, errLimited))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// checkFirmware — GET /devices/firmware/update (checkFirmwareUpdate,
// FR-19b, US-307): 200 с предложением либо 204. Сервер OTA выключен
// (firmware.bucket пуст) — 204: обновлений нет.
func (s *server) checkFirmware(w http.ResponseWriter, r *http.Request) {
	current := r.URL.Query().Get("currentVersion")
	if current == "" || utf8.RuneCountInString(current) > 64 || !utf8.ValidString(current) {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.BadRequest, errCurrentVersion))
		return
	}
	if s.opts.Firmware == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	id := deviceFromContext(r.Context())
	offer, ok, err := s.opts.Firmware.Check(r.Context(), id, current)
	if err != nil {
		s.opts.Problems.Write(w, r, err)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.opts.Logger.InfoContext(r.Context(), "обновление прошивки предложено", "device_id", id,
		"current", current, "version", offer.Version)
	out := api.FirmwareUpdate{
		ReleaseId:     offer.ReleaseID,
		Version:       offer.Version,
		SecureVersion: offer.SecureVersion,
		SizeBytes:     offer.Size,
		Sha256:        offer.SHA256,
		ImagePath:     BaseURL + "/devices/firmware/" + offer.ReleaseID.String() + "/image",
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(out) //nolint:errcheck // ответ записан; обрыв — повтор устройства
}

// firmwareImage — GET /devices/firmware/{releaseId}/image
// (downloadFirmwareImage): образ предложенного выпуска потоком из
// хранилища; длина — из сведений выпуска, контрольную сумму устройство
// сверяет с предложением.
func (s *server) firmwareImage(w http.ResponseWriter, r *http.Request) {
	releaseID, err := uuid.Parse(r.PathValue("releaseId"))
	if err != nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.BadRequest, errReleaseID))
		return
	}
	if s.opts.Firmware == nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.NotFound, errFirmwareOff))
		return
	}
	id := deviceFromContext(r.Context())
	body, release, err := s.opts.Firmware.Image(r.Context(), id, releaseID)
	if err != nil {
		s.opts.Problems.Write(w, r, err)
		return
	}
	defer body.Close() //nolint:errcheck // поток хранилища только читается
	w.Header().Set("Content-Type", ota.ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(release.Size))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	n, err := io.Copy(w, body)
	if err != nil {
		// Заголовки уже отправлены: устройство увидит обрыв, проверит длину
		// и контрольную сумму и повторит загрузку.
		s.opts.Logger.WarnContext(r.Context(), "загрузка образа прервана", "device_id", id,
			"version", release.Version.String(), "sent", n, "err", err)
		return
	}
	s.opts.Logger.InfoContext(r.Context(), "образ прошивки отдан", "device_id", id,
		"version", release.Version.String(), "bytes", n)
}

// outcomes — результат отчёта контракта → domain.Outcome.
var outcomes = map[api.FirmwareUpdateReportOutcome]domain.Outcome{
	api.FirmwareUpdateReportOutcomeSucceeded:  domain.OutcomeSucceeded,
	api.FirmwareUpdateReportOutcomeFailed:     domain.OutcomeFailed,
	api.FirmwareUpdateReportOutcomeRolledBack: domain.OutcomeRolledBack,
}

// reportFirmware — POST /devices/firmware/report (reportFirmwareUpdate):
// результат обновления. Повтор того же отчёта безвреден.
func (s *server) reportFirmware(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ReleaseID string  `json:"releaseId"`
		Outcome   string  `json:"outcome"`
		Reason    *string `json:"reason"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxReportBody+1))
	if err != nil || len(raw) > maxReportBody || json.Unmarshal(raw, &body) != nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.BadRequest, errReportBody))
		return
	}
	var violations []apperr.Violation
	releaseID, err := uuid.Parse(body.ReleaseID)
	if err != nil {
		violations = append(violations, apperr.Violation{Pointer: "/releaseId", Detail: "ожидается UUID выпуска", Code: "format"})
	}
	outcome, ok := outcomes[api.FirmwareUpdateReportOutcome(body.Outcome)]
	if !ok {
		violations = append(violations, apperr.Violation{Pointer: "/outcome",
			Detail: "допустимые значения: succeeded, failed, rolledBack", Code: "enum"})
	}
	reason := ""
	if body.Reason != nil {
		reason = *body.Reason
		if utf8.RuneCountInString(reason) > 200 {
			violations = append(violations, apperr.Violation{Pointer: "/reason", Detail: "не длиннее 200 символов", Code: "maxLength"})
		}
	}
	if len(violations) > 0 {
		s.opts.Problems.Write(w, r, apperr.InvalidInput(violations...))
		return
	}
	if s.opts.Firmware == nil {
		s.opts.Problems.Write(w, r, apperr.Wrap(apperr.NotFound, errFirmwareOff))
		return
	}
	if err := s.opts.Firmware.Report(r.Context(), deviceFromContext(r.Context()), releaseID, outcome, reason); err != nil {
		s.opts.Problems.Write(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
