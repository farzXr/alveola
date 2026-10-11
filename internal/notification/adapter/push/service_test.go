package push_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"alveola/internal/notification/adapter/push"
	"alveola/internal/platform/config"
)

// Пара VAPID тестов (порождена alveola webpush keys).
const (
	testVAPIDPublic  = "BIYSftUzj-gIs4oh75VMgXczX-HqmBqa01CSDeN8_2bU3HV02hC1QNhxSQWmH42nNTcmqeYB1cGDmoQl_dqsk-8" // gitleaks:allow -- открытый ключ тестов
	testVAPIDPrivate = "EB6PapSYNxWO1bW8dra6MB3Xa0SL0m-r27B53OCmJTg"                                             // #nosec G101 -- ключ тестов, gitleaks:allow
)

func vapidConfig() config.WebPush {
	return config.WebPush{VAPIDPublicKey: testVAPIDPublic, VAPIDPrivateKey: testVAPIDPrivate,
		Subject: "mailto:ops@alveola.test"}
}

// received — запрос, принятый поддельной службой push.
type received struct {
	header http.Header
	body   []byte
}

// service — поддельная служба push браузера (TLS, как настоящие):
// принимает сообщения подписки и отвечает status.
type service struct {
	srv    *httptest.Server
	mu     sync.Mutex
	got    []received
	status int
	// browser — ключи подписки «браузера»: ими тест расшифровывает
	// нагрузку, как браузер.
	browser *ecdh.PrivateKey
	auth    []byte
}

func newService(t *testing.T) *service {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	require.NoError(t, err)
	auth := make([]byte, 16)
	_, err = rand.Read(auth)
	require.NoError(t, err)
	s := &service{status: http.StatusCreated, browser: priv, auth: auth}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body) //nolint:errcheck // тест
		s.mu.Lock()
		s.got = append(s.got, received{header: r.Header.Clone(), body: body})
		status := s.status
		s.mu.Unlock()
		w.Header().Set("Location", "https://push.example/m/1")
		w.WriteHeader(status)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// subscription — подписка браузера строкой JSON (PushSubscription.toJSON()).
func (s *service) subscription(path string) string {
	raw, _ := json.Marshal(map[string]any{ //nolint:errcheck // тест
		"endpoint":       s.srv.URL + path,
		"expirationTime": nil,
		"keys": map[string]string{
			"p256dh": base64.RawURLEncoding.EncodeToString(s.browser.PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(s.auth),
		},
	})
	return string(raw)
}

func (s *service) last(t *testing.T) received {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.got, "служба push ничего не получила")
	return s.got[len(s.got)-1]
}

func (s *service) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.got)
}

func (s *service) setStatus(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = code
}

// adapter — провайдер с поддельной службой в перечне и её клиентом TLS.
func (s *service) adapter(t *testing.T) *push.WebPush {
	t.Helper()
	wp, err := push.New(vapidConfig(), push.Config{
		AllowedHosts: []string{strings.TrimPrefix(s.srv.URL, "https://")}, HTTPClient: s.srv.Client()})
	require.NoError(t, err)
	return wp
}

// decrypt расшифровывает тело сообщения так, как это делает браузер
// (RFC 8291, aes128gcm RFC 8188): заголовок — salt (16), размер записи
// (4), длина ключа (1), публичный ключ сервера; ключ — ECDH ключа
// браузера и сервера, HKDF с секретом auth. Возвращает открытый текст
// без дополнения и размер записи.
func (s *service) decrypt(t *testing.T, body []byte) ([]byte, uint32) {
	t.Helper()
	require.Greater(t, len(body), 21)
	salt, rs, idLen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	serverKey, ct := body[21:21+idLen], body[21+idLen:]
	pub, err := ecdh.P256().NewPublicKey(serverKey)
	require.NoError(t, err)
	shared, err := s.browser.ECDH(pub)
	require.NoError(t, err)
	info := append([]byte("WebPush: info\x00"), s.browser.PublicKey().Bytes()...)
	info = append(info, serverKey...)
	ikm, err := hkdf.Key(sha256.New, shared, s.auth, string(info), 32)
	require.NoError(t, err)
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	require.NoError(t, err)
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	require.NoError(t, err)
	block, err := aes.NewCipher(cek)
	require.NoError(t, err)
	gcm, err := cipher.NewGCM(block)
	require.NoError(t, err)
	plain, err := gcm.Open(nil, nonce, ct, nil)
	require.NoError(t, err, "нагрузка расшифровывается ключами подписки")
	plain = []byte(strings.TrimRight(string(plain), "\x00"))
	require.NotEmpty(t, plain)
	require.Equal(t, byte(2), plain[len(plain)-1], "разделитель последней записи")
	return plain[:len(plain)-1], rs
}

// verifyVAPID проверяет заголовок Authorization «vapid t=<JWT>, k=<ключ>»
// (RFC 8292): ключ — публичный ключ сервера, подпись JWT ES256 им
// проверяется, aud — источник службы push, sub — контакт оператора.
// Возвращает утверждения JWT.
func verifyVAPID(t *testing.T, header string) map[string]any {
	t.Helper()
	require.True(t, strings.HasPrefix(header, "vapid t="), header)
	token, k, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	require.True(t, ok, header)
	require.Equal(t, testVAPIDPublic, k)
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3)
	pubBytes, err := base64.RawURLEncoding.DecodeString(testVAPIDPublic)
	require.NoError(t, err)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubBytes)
	require.NoError(t, err)
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	require.NoError(t, err)
	require.Len(t, sig, 64)
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	require.True(t, ecdsa.Verify(pub, digest[:],
		new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])), "подпись JWT VAPID")
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(claims, &out))
	return out
}
