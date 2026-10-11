package httpin

import (
	"context"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/ratelimit"
)

// BaseURL — префикс сервера device контракта (https://device.alveola.ru/api/v1).
const BaseURL = "/api/v1"

// Маршруты операций сервера device (alveola-api.yaml, servers).
const (
	BootstrapPattern = http.MethodPost + " " + BaseURL + "/devices/bootstrap"
	RotatePattern    = http.MethodPost + " " + BaseURL + "/devices/certificate/rotate"
)

// RateLimiter — ограничение частоты (platform/ratelimit.Limiter).
type RateLimiter interface {
	Take(ctx context.Context, keys ...ratelimit.Key) (ratelimit.Decision, error)
}

// Пределы первичного выпуска (10f/01, rateLimitRule): 5 запросов в час
// на отпечаток заводского сертификата и 60 — на подсеть /24 (IPv6 — /64).
// Без них один скомпрометированный заводской ключ даёт неограниченный
// выпуск, а поток запросов — отказ в обслуживании центра.
var (
	BootstrapPerFingerprint = ratelimit.Limit{Max: 5, Window: time.Hour}
	BootstrapPerNetwork     = ratelimit.Limit{Max: 60, Window: time.Hour}
	// RotatePerDevice — предел ротации (R1.1.6): 5 запросов в час на
	// устройство. Штатно устройство ротирует раз в 90 суток и повторяет
	// запрос лишь после обрыва; прошивка в цикле иначе выпускала бы
	// сертификаты (и отзывала замены) без остановки.
	RotatePerDevice = ratelimit.Limit{Max: 5, Window: time.Hour}
)

// Options — зависимости точки входа.
type Options struct {
	// Provisioning — порт выпуска сертификатов (R1.1.3).
	Provisioning port.DeviceProvisioning
	// Trust — наборы доверия: какой иерархией выпущен сертификат клиента.
	Trust *Trust
	// Firmware — сервер обновления прошивки (R1.2.1); nil — выключен
	// (firmware.bucket пуст): проверка отвечает 204, загрузка и отчёт —
	// 404.
	Firmware Firmware
	// Limiter — ограничение частоты; nil — без ограничения.
	Limiter RateLimiter
	// Problems — ответ об ошибке (RFC 9457; problem.Mapper Gateway).
	Problems httpx.ProblemWriter
	Logger   *slog.Logger
}

// Handler — маршруты точки входа: первичный выпуск по заводскому
// сертификату (bootstrapDevice, R1.1.3), ротация по операционному
// (rotateDeviceCertificate, R1.1.6) и обновление прошивки по
// операционному (checkFirmwareUpdate, downloadFirmwareImage,
// reportFirmwareUpdate; R1.2.1).
func Handler(opts Options) http.Handler {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	s := &server{opts: opts}
	mux := http.NewServeMux()
	mux.Handle(BootstrapPattern, s.requireChain(ChainFactory, s.limitBootstrap(http.HandlerFunc(s.bootstrap))))
	mux.Handle(RotatePattern, s.requireChain(ChainOperational, s.limitRotate(http.HandlerFunc(s.rotate))))
	firmware := func(h http.HandlerFunc) http.Handler {
		return s.requireChain(ChainOperational, s.operational(s.limitFirmware(h)))
	}
	mux.Handle(FirmwareCheckPattern, firmware(s.checkFirmware))
	mux.Handle(FirmwareImagePattern, firmware(s.firmwareImage))
	mux.Handle(FirmwareReportPattern, firmware(s.reportFirmware))
	return mux
}

type server struct {
	opts Options
}

// Peer — субъект запроса точки входа: иерархия и проверенный сертификат
// клиента; для заводского — идентичность устройства (10f/01,
// DeviceIdentity; только из сертификата, M-16).
type Peer struct {
	Kind        ChainKind
	Certificate *x509.Certificate
	Identity    domain.Identity
}

type peerKey struct{}

// PeerFromContext — субъект запроса (после requireChain).
func PeerFromContext(ctx context.Context) (Peer, bool) {
	p, ok := ctx.Value(peerKey{}).(Peer)
	return p, ok
}

var (
	errWrongChain = errors.New("httpin: сертификат клиента не той иерархии")
	errLimited    = errors.New("httpin: превышена частота запросов выпуска")
)

// requireChain пропускает запрос только с сертификатом иерархии want:
// первичный выпуск — по заводскому, ротация — по операционному (10f/01,
// 10f/03). Чужая иерархия — 401: для этой операции предъявленный
// сертификат недействителен (ответ 401 контракта).
func (s *server) requireChain(want ChainKind, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind, cert := s.opts.Trust.Classify(r.TLS)
		if kind != want {
			s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: сертификат не той иерархии",
				"want", want.String(), "got", kind.String())
			s.opts.Problems.Write(w, r, apperr.Wrap(apperr.Unauthenticated, errWrongChain))
			return
		}
		p := Peer{Kind: kind, Certificate: cert}
		if kind == ChainFactory {
			id, err := domain.IdentityFromFactory(cert)
			if err != nil {
				s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: заводской сертификат не по профилю", "err", err)
				s.opts.Problems.Write(w, r, apperr.Wrap(apperr.Unauthenticated, err))
				return
			}
			p.Identity = id
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), peerKey{}, p)))
	})
}

// limitBootstrap — пределы первичного выпуска по отпечатку заводского
// сертификата и подсети обратившегося (адрес — после протокола PROXY
// балансировщика, ProxyListener). Недоступность Redis запрос не
// останавливает (13a, раздел 11.5: «fail-open, но с алертом»).
func (s *server) limitBootstrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.opts.Limiter == nil {
			next.ServeHTTP(w, r)
			return
		}
		p, _ := PeerFromContext(r.Context())
		keys := []ratelimit.Key{{
			Name:  "bootstrap:fingerprint:" + hex.EncodeToString(p.Identity.FactoryFingerprint[:]),
			Limit: BootstrapPerFingerprint,
		}}
		if addr, ok := httpx.ClientIPFromContext(r.Context()); ok {
			keys = append(keys, ratelimit.Key{Name: "bootstrap:network:" + NetworkKey(addr), Limit: BootstrapPerNetwork})
		}
		d, err := s.opts.Limiter.Take(r.Context(), keys...)
		switch {
		case err != nil:
			s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: ограничение частоты недоступно", "err", err)
		case !d.Allowed:
			s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: превышена частота выпуска",
				"device_id", p.Identity.DeviceID, "key", d.Exceeded)
			s.opts.Problems.Write(w, r, apperr.Limited(apperr.RateLimit{
				Limit: d.Limit, Remaining: d.Remaining, ResetAt: d.ResetAt, RetryAfter: d.RetryAfter,
			}, errLimited))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitRotate — предел ротации на устройство (CN операционного
// сертификата). Как у первичного выпуска, недоступность Redis запрос не
// останавливает.
func (s *server) limitRotate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.opts.Limiter == nil {
			next.ServeHTTP(w, r)
			return
		}
		p, _ := PeerFromContext(r.Context())
		d, err := s.opts.Limiter.Take(r.Context(), ratelimit.Key{
			Name: "rotate:device:" + p.Certificate.Subject.CommonName, Limit: RotatePerDevice,
		})
		switch {
		case err != nil:
			s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: ограничение частоты недоступно", "err", err)
		case !d.Allowed:
			s.opts.Logger.WarnContext(r.Context(), "точка входа устройств: превышена частота ротации",
				"device", p.Certificate.Subject.CommonName)
			s.opts.Problems.Write(w, r, apperr.Limited(apperr.RateLimit{
				Limit: d.Limit, Remaining: d.Remaining, ResetAt: d.ResetAt, RetryAfter: d.RetryAfter,
			}, errLimited))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// NetworkKey — подсеть адреса: /24 у IPv4, /64 у IPv6.
func NetworkKey(a netip.Addr) string {
	a = a.Unmap()
	bits := 24
	if a.Is6() {
		bits = 64
	}
	p, err := a.Prefix(bits)
	if err != nil {
		return a.String()
	}
	return p.String()
}
