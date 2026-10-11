package httpin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"

	identityport "alveola/internal/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/httpx"
)

// Recovery — восстановление доступа (requestPasswordReset; FR-6, US-104).
// Операция без аутентификации (security: [] контракта), поэтому
// обработчик — вне строгого сервера, как вход BFF (Options.Public).
type Recovery struct {
	identity identityport.Identity
	pw       httpx.ProblemWriter
}

// NewRecovery возвращает обработчик.
func NewRecovery(identity identityport.Identity, pw httpx.ProblemWriter) *Recovery {
	return &Recovery{identity: identity, pw: pw}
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
// (FR-6: иначе операция — средство проверки наличия адреса).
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
	if _, err := h.identity.RequestPasswordReset(r.Context(), identityport.RequestPasswordResetRequest{Email: *body.Email}); err != nil {
		h.pw.Write(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
}
