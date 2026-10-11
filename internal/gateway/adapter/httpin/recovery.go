package httpin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"net/netip"
	"strings"
	"time"

	identityport "alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/ratelimit"
)

// Recovery — восстановление доступа (requestPasswordReset; FR-6, US-104).
// Операция без аутентификации (security: [] контракта), поэтому
// обработчик — вне строгого сервера, как вход BFF (Options.Public).
type Recovery struct {
	identity identityport.Identity
	pw       httpx.ProblemWriter
	limiter  RateLimiter
	logger   *slog.Logger
}

// RateLimiter — ограничение частоты (platform/ratelimit.Limiter).
type RateLimiter interface {
	Take(ctx context.Context, keys ...ratelimit.Key) (ratelimit.Decision, error)
}

// Пределы восстановления доступа (R0.5.3). Каталог пределов для операции
// их не задаёт (R0.4.5); выбраны по 13a-technology-stack.md, раздел
// 11.3: анонимный вызов ограничивается по адресу и по подсети
// обратившегося. Законному пользователю нужны единицы запросов; десять с
// адреса и тридцать с подсети за 15 минут не мешают и офису за одним
// адресом, а поток с одного узла останавливают.
var (
	resetPerAddress = ratelimit.Limit{Max: 10, Window: 15 * time.Minute}
	resetPerNetwork = ratelimit.Limit{Max: 30, Window: 15 * time.Minute}
	// resetPerEmail — запросов на один адрес почты в час. Сверх предела
	// запрос молча не выполняется (202 без письма): отказ 429 по адресу
	// почты позволял бы любому заблокировать восстановление чужой учётной
	// записи, а письма сверх трёх в час — засорять чужой ящик. Ответ при
	// этом прежний и от существования учётной записи не зависит (FR-6).
	resetPerEmail = ratelimit.Limit{Max: 3, Window: time.Hour}
)

// NewRecovery возвращает обработчик. limiter — ограничение частоты
// (R0.5.3); nil — без ограничения (контрактный тест, где Schemathesis
// шлёт сотни запросов с одного адреса).
func NewRecovery(identity identityport.Identity, pw httpx.ProblemWriter, limiter RateLimiter, logger *slog.Logger) *Recovery {
	if logger == nil {
		logger = slog.Default()
	}
	return &Recovery{identity: identity, pw: pw, limiter: limiter, logger: logger}
}

// networkKey — подсеть обратившегося: /24 у IPv4, /64 у IPv6 (13a, раздел
// 11.3: «IP и подсеть /24»).
func networkKey(a netip.Addr) string {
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

// emailKey — адрес почты в имени ключа Redis — только хешем: имена
// ключей видны в снимках Redis, а адрес — персональные данные.
func emailKey(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(email)))
	return hex.EncodeToString(sum[:])
}

// limit применяет пределы: false — ответ уже записан (429) либо запрос
// не выполняется молча (предел адреса почты, 202). Недоступность Redis
// запрос не останавливает (13a, раздел 11.5: «fail-open, но с алертом»).
func (h *Recovery) limit(w http.ResponseWriter, r *http.Request, email string) bool {
	if h.limiter == nil {
		return true
	}
	ctx := r.Context()
	if addr, ok := httpx.ClientIPFromContext(ctx); ok {
		addr = addr.Unmap()
		d, err := h.limiter.Take(ctx,
			ratelimit.Key{Name: "pwreset:address:" + addr.String(), Limit: resetPerAddress},
			ratelimit.Key{Name: "pwreset:network:" + networkKey(addr), Limit: resetPerNetwork})
		switch {
		case err != nil:
			h.logger.WarnContext(ctx, "восстановление доступа: ограничение частоты недоступно", "err", err)
		case !d.Allowed:
			h.pw.Write(w, r, apperr.Limited(apperr.RateLimit{
				Limit: d.Limit, Remaining: d.Remaining, ResetAt: d.ResetAt, RetryAfter: d.RetryAfter,
			}, errResetLimited))
			return false
		}
	}
	d, err := h.limiter.Take(ctx, ratelimit.Key{Name: "pwreset:email:" + emailKey(email), Limit: resetPerEmail})
	switch {
	case err != nil:
		h.logger.WarnContext(ctx, "восстановление доступа: ограничение частоты недоступно", "err", err)
	case !d.Allowed:
		accepted(w)
		return false
	}
	return true
}

var errResetLimited = errors.New("httpin: превышена частота запросов восстановления доступа")

// accepted — ответ 202 восстановления доступа.
func accepted(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
}

// Public — операции без аутентификации (Options.Public).
func (h *Recovery) Public() map[string]http.Handler {
	return map[string]http.Handler{
		http.MethodPost + " " + BaseURL + "/auth/password-reset": http.HandlerFunc(h.requestPasswordReset),
	}
}

// maxResetBody — тело запроса: один адрес.
const maxResetBody = 4 << 10

var errResetBody = errors.New("httpin: тело запроса восстановления не разбирается")

// requestPasswordReset — POST /auth/password-reset: 202 для любого
// корректного адреса — и существующего, и несуществующего; письмо
// отправляет Keycloak, если учётная запись есть. Identity ставит запрос в
// очередь и отвечает сразу, поэтому одинаковы и тело, и время ответа
// (FR-6: иначе операция — средство проверки наличия адреса). С R0.5.3 —
// пределы частоты по адресу и подсети обратившегося (429 rate-limited с
// Retry-After) и по адресу почты (молча, 202).
func (h *Recovery) requestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email *string `json:"email"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxResetBody+1))
	if err != nil || len(raw) > maxResetBody || json.Unmarshal(raw, &body) != nil {
		h.pw.Write(w, r, apperr.Wrap(apperr.BadRequest, errResetBody))
		return
	}
	if body.Email == nil {
		h.pw.Write(w, r, apperr.InvalidInput(apperr.Violation{Pointer: "/email", Detail: "адрес обязателен", Code: "required"}))
		return
	}
	// Формат адреса (format: email контракта) проверяется до вызова
	// модуля: отказ по формату не зависит от существования учётной записи.
	if a, err := mail.ParseAddress(*body.Email); err != nil || a.Address != *body.Email {
		h.pw.Write(w, r, apperr.InvalidInput(apperr.Violation{Pointer: "/email", Detail: "неверный адрес электронной почты", Code: "invalid-format"}))
		return
	}
	if !h.limit(w, r, *body.Email) {
		return
	}
	if _, err := h.identity.RequestPasswordReset(r.Context(), identityport.RequestPasswordResetRequest{Email: *body.Email}); err != nil {
		h.pw.Write(w, r, err)
		return
	}
	accepted(w)
}
