package testkit

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Поддельные провайдеры push мобильного приложения (R2.7.3): тесты не
// обращаются к настоящим RuStore Push и FCM — серверы ниже повторяют их
// API настолько, насколько его использует адаптер
// (internal/notification/adapter/push): адрес и метод, заголовок
// Authorization, форму тела, ответ успеха и ответы об ошибке в формате
// google.rpc.Status. Источники:
//   - RuStore Push: https://www.rustore.ru/help/sdk/push-notifications/send-push-notifications
//     — POST /v1/projects/{project_id}/messages:send, Authorization:
//     Bearer {сервисный токен}, успех — 200 и {}, ошибки INVALID_ARGUMENT
//     (400), NOT_FOUND (404, токен недействителен), PERMISSION_DENIED (403),
//     предел тела 4096 байт;
//   - FCM HTTP v1: https://firebase.google.com/docs/reference/fcm/rest/v1/projects.messages/send
//     и https://firebase.google.com/docs/reference/fcm/rest/v1/ErrorCode —
//     успех — 200 и {"name":"projects/{p}/messages/{id}"}, ошибки с
//     details[].errorCode (UNREGISTERED 404, SENDER_ID_MISMATCH 403,
//     INVALID_ARGUMENT 400, QUOTA_EXCEEDED 429, UNAVAILABLE 503);
//   - выдача токена доступа сервисному аккаунту — JWT bearer grant
//     (RFC 7523, https://developers.google.com/identity/protocols/oauth2/service-account#httprest):
//     POST token_uri, grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer,
//     assertion — JWT RS256 с iss = client_email, scope, aud = token_uri.

// PushMessage — сообщение, принятое поддельным провайдером.
type PushMessage struct {
	Token string
	Data  map[string]string
	// Title, Body — уведомление; пусто — сообщение только с данными.
	Title, Body string
	// ChannelID — канал уведомлений Android.
	ChannelID string
	// Priority — приоритет Android (у FCM); TTL — срок хранения.
	Priority, TTL string
	// Raw — тело запроса целиком (проверка отсутствия персональных
	// данных, TC-NFR-COMPL2-02).
	Raw string
}

// PushFailure — ответ об ошибке на сообщения одному токену: HTTP-статус,
// статус google.rpc и код ошибки FCM (у RuStore — пусто).
type PushFailure struct {
	HTTP    int
	Status  string
	FCMCode string
}

// pushRecorder — общая часть поддельных провайдеров.
type pushRecorder struct {
	mu       sync.Mutex
	messages []PushMessage
	fail     map[string]PushFailure
}

// Fail задаёт ответ об ошибке на сообщения токену token.
func (r *pushRecorder) Fail(token string, f PushFailure) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail == nil {
		r.fail = map[string]PushFailure{}
	}
	r.fail[token] = f
}

// Messages — принятые сообщения в порядке приёма.
func (r *pushRecorder) Messages() []PushMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]PushMessage(nil), r.messages...)
}

// WaitMessage ждёт до timeout (0 — только проверяет принятые) сообщение
// токену token с данными type = kind и возвращает его.
func (r *pushRecorder) WaitMessage(t testing.TB, token, kind string, timeout time.Duration) PushMessage {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		for _, m := range r.Messages() {
			if m.Token == token && m.Data["type"] == kind {
				return m
			}
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("провайдер push: нет сообщения %q токену …%s за %s", kind, tail(token), timeout)
	return PushMessage{}
}

// accept разбирает тело message и записывает сообщение; возвращает ответ
// об ошибке, заданный для токена (ok = false — ответить ошибкой).
func (r *pushRecorder) accept(raw []byte) (PushMessage, PushFailure, bool, error) {
	var body struct {
		Message struct {
			Token        string            `json:"token"`
			Data         map[string]string `json:"data"`
			Notification *struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			} `json:"notification"`
			Android *struct {
				Priority     string `json:"priority"`
				TTL          string `json:"ttl"`
				Notification *struct {
					ChannelID string `json:"channel_id"`
				} `json:"notification"`
			} `json:"android"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return PushMessage{}, PushFailure{}, false, err
	}
	m := PushMessage{Token: body.Message.Token, Data: body.Message.Data, Raw: string(raw)}
	if n := body.Message.Notification; n != nil {
		m.Title, m.Body = n.Title, n.Body
	}
	if a := body.Message.Android; a != nil {
		m.Priority, m.TTL = a.Priority, a.TTL
		if a.Notification != nil {
			m.ChannelID = a.Notification.ChannelID
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.fail[m.Token]; ok {
		return m, f, false, nil
	}
	r.messages = append(r.messages, m)
	return m, PushFailure{}, true, nil
}

// RuStorePush — поддельный RuStore Push API.
type RuStorePush struct {
	pushRecorder
	// URL — адрес сервера (rustore_push.base_url).
	URL          string
	ProjectID    string
	ServiceToken string
}

// NewRuStorePush запускает поддельный RuStore Push; сервер закрывается с
// концом теста.
func NewRuStorePush(t testing.TB) *RuStorePush {
	t.Helper()
	r := &RuStorePush{ProjectID: "alveola-" + uuid.NewString()[:8], ServiceToken: "rs-" + uuid.NewString()}
	srv := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(srv.Close)
	r.URL = srv.URL
	return r
}

func (r *RuStorePush) serve(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || req.URL.Path != "/v1/projects/"+r.ProjectID+"/messages:send" {
		rpcError(w, http.StatusNotFound, "NOT_FOUND", "", "unknown method")
		return
	}
	if req.Header.Get("Authorization") != "Bearer "+r.ServiceToken {
		rpcError(w, http.StatusForbidden, "PERMISSION_DENIED", "", "invalid service token")
		return
	}
	raw, ok := readBody(w, req)
	if !ok {
		return
	}
	// Предел тела сообщения RuStore Push — 4096 байт.
	if len(raw) > 4096 {
		rpcError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "", "message is too big")
		return
	}
	m, f, accepted, err := r.accept(raw)
	switch {
	case err != nil || m.Token == "":
		rpcError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "", "invalid message")
	case m.Title != "" && m.Body == "" || m.Title == "" && m.Body != "":
		rpcError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "", "notification requires title and body")
	case !accepted:
		rpcError(w, f.HTTP, f.Status, "", "rejected")
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}")) //nolint:errcheck // ответ поддельного сервера
	}
}

// FCMPush — поддельный FCM HTTP v1 с выдачей токена доступа сервисному
// аккаунту.
type FCMPush struct {
	pushRecorder
	// URL — адрес API (fcm.base_url) и выдачи токена (token_uri ключа).
	URL       string
	ProjectID string
	// ServiceAccount — ключ сервисного аккаунта (fcm.service_account):
	// JSON с закрытым ключом RSA этого сервера и token_uri на него.
	ServiceAccount string
	email          string
	key            *rsa.PrivateKey
	mu             sync.Mutex
	issued         map[string]bool
	tokenRequests  int
}

// NewFCMPush запускает поддельный FCM; сервер закрывается с концом теста.
func NewFCMPush(t testing.TB) *FCMPush {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("FCM: ключ сервисного аккаунта: %v", err)
	}
	f := &FCMPush{ProjectID: "alveola-" + uuid.NewString()[:8], key: key, issued: map[string]bool{}}
	f.email = "push@" + f.ProjectID + ".iam.gserviceaccount.com"
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("FCM: ключ сервисного аккаунта: %v", err)
	}
	sa, err := json.Marshal(map[string]string{
		"type": "service_account", "project_id": f.ProjectID, "private_key_id": "k1",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": f.email, "token_uri": srv.URL + "/token",
	})
	if err != nil {
		t.Fatalf("FCM: ключ сервисного аккаунта: %v", err)
	}
	f.ServiceAccount = string(sa)
	return f
}

// TokenRequests — сколько раз выдавался токен доступа.
func (f *FCMPush) TokenRequests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokenRequests
}

func (f *FCMPush) serve(w http.ResponseWriter, req *http.Request) {
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/token":
		f.token(w, req)
	case req.Method == http.MethodPost && req.URL.Path == "/v1/projects/"+f.ProjectID+"/messages:send":
		f.send(w, req)
	default:
		rpcError(w, http.StatusNotFound, "NOT_FOUND", "", "unknown method")
	}
}

// token — выдача токена доступа по JWT сервисного аккаунта (RFC 7523):
// подпись RS256 ключом аккаунта, издатель, область и аудитория.
func (f *FCMPush) token(w http.ResponseWriter, req *http.Request) {
	if err := req.ParseForm(); err != nil || req.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
		oauthError(w, "unsupported_grant_type")
		return
	}
	parts := strings.Split(req.PostForm.Get("assertion"), ".")
	if len(parts) != 3 {
		oauthError(w, "invalid_grant")
		return
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, digest[:], sig) != nil {
		oauthError(w, "invalid_grant")
		return
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Iss   string `json:"iss"`
		Scope string `json:"scope"`
		Aud   string `json:"aud"`
		Exp   int64  `json:"exp"`
	}
	if err != nil || json.Unmarshal(payload, &claims) != nil || claims.Iss != f.email ||
		claims.Scope != "https://www.googleapis.com/auth/firebase.messaging" || claims.Aud != f.URL+"/token" ||
		time.Unix(claims.Exp, 0).Before(time.Now()) {
		oauthError(w, "invalid_grant")
		return
	}
	access := "ya29." + uuid.NewString()
	f.mu.Lock()
	f.issued[access] = true
	f.tokenRequests++
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck // ответ поддельного сервера
		"access_token": access, "token_type": "Bearer", "expires_in": 3600})
}

func (f *FCMPush) send(w http.ResponseWriter, req *http.Request) {
	access := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	ok := f.issued[access]
	f.mu.Unlock()
	if !ok {
		rpcError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "invalid access token")
		return
	}
	raw, read := readBody(w, req)
	if !read {
		return
	}
	m, fl, accepted, err := f.accept(raw)
	switch {
	case err != nil || m.Token == "":
		rpcError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "invalid message")
	case !accepted:
		rpcError(w, fl.HTTP, fl.Status, fl.FCMCode, "rejected")
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{ //nolint:errcheck // ответ поддельного сервера
			"name": "projects/" + f.ProjectID + "/messages/" + uuid.NewString()})
	}
}

// readBody — тело запроса JSON; ошибка — ответ 400.
func readBody(w http.ResponseWriter, req *http.Request) ([]byte, bool) {
	if !strings.HasPrefix(req.Header.Get("Content-Type"), "application/json") {
		rpcError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "", "content type")
		return nil, false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<20))
	if err != nil {
		rpcError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "", "body")
		return nil, false
	}
	return raw, true
}

// rpcError — ответ об ошибке в формате google.rpc.Status, как у RuStore
// Push и FCM; fcmCode — details[].errorCode у FCM.
func rpcError(w http.ResponseWriter, code int, status, fcmCode, message string) {
	body := map[string]any{"code": code, "status": status, "message": message}
	if fcmCode != "" {
		body["details"] = []map[string]string{{
			"@type": "type.googleapis.com/google.firebase.fcm.v1.FcmError", "errorCode": fcmCode}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body}) //nolint:errcheck // ответ поддельного сервера
}

// oauthError — отказ выдачи токена (RFC 6749, раздел 5.2).
func oauthError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code}) //nolint:errcheck // ответ поддельного сервера
}

// tail — последние четыре символа токена для сообщения об ошибке теста.
func tail(s string) string {
	if len(s) <= 4 {
		return s
	}
	return s[len(s)-4:]
}
