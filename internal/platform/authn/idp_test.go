package authn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

// fakeIdP — поставщик идентичности в httptest: документы обнаружения и
// наборы ключей двух областей, как у Keycloak (/realms/<область>/…).
type fakeIdP struct {
	srv *httptest.Server

	mu   sync.Mutex
	keys map[string][]jose.JSONWebKey // область → открытые ключи

	jwksHits atomic.Int64
	failJWKS atomic.Bool
}

const (
	clientRealm   = "alveola"
	platformRealm = "alveola-platform"
	clientID      = "alveola-bff"
	platformID    = "alveola-support"
)

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	idp := &fakeIdP{keys: map[string][]jose.JSONWebKey{}}
	mux := http.NewServeMux()
	for _, realm := range []string{clientRealm, platformRealm} {
		mux.HandleFunc("GET /realms/"+realm+"/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]string{
				"issuer":   idp.issuer(realm),
				"jwks_uri": idp.issuer(realm) + "/protocol/openid-connect/certs",
			})
		})
		mux.HandleFunc("GET /realms/"+realm+"/protocol/openid-connect/certs", func(w http.ResponseWriter, _ *http.Request) {
			idp.jwksHits.Add(1)
			if idp.failJWKS.Load() {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			idp.mu.Lock()
			defer idp.mu.Unlock()
			writeJSON(w, jose.JSONWebKeySet{Keys: idp.keys[realm]})
		})
	}
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)
	return idp
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck // тестовый сервер
}

func (idp *fakeIdP) issuer(realm string) string { return idp.srv.URL + "/realms/" + realm }

func (idp *fakeIdP) config() config.OIDC {
	return config.OIDC{
		IssuerURL: idp.issuer(clientRealm), ClientID: clientID,
		PlatformIssuerURL: idp.issuer(platformRealm), PlatformClientID: platformID,
	}
}

// signer — закрытый ключ с идентификатором.
type signer struct {
	kid string
	alg jose.SignatureAlgorithm
	key crypto.Signer
}

func newRSASigner(t *testing.T, kid string) signer {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	return signer{kid: kid, alg: jose.RS256, key: k}
}

func newECSigner(t *testing.T, kid string) signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return signer{kid: kid, alg: jose.ES256, key: k}
}

// publish делает открытый ключ доступным в наборе области.
func (idp *fakeIdP) publish(realm string, s signer) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.keys[realm] = append(idp.keys[realm], jose.JSONWebKey{
		Key: s.key.Public(), KeyID: s.kid, Algorithm: string(s.alg), Use: "sig",
	})
}

func (s signer) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	js, err := jose.NewSigner(jose.SigningKey{Algorithm: s.alg, Key: jose.JSONWebKey{Key: s.key, KeyID: s.kid}},
		(&jose.SignerOptions{}).WithType("JWT"))
	require.NoError(t, err)
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	obj, err := js.Sign(payload)
	require.NoError(t, err)
	raw, err := obj.CompactSerialize()
	require.NoError(t, err)
	return raw
}

// clientClaims — утверждения токена доступа области клиентов Keycloak.
func (idp *fakeIdP) clientClaims(now time.Time, user, tenant uuid.UUID) map[string]any {
	return map[string]any{
		"iss":       idp.issuer(clientRealm),
		"sub":       user.String(),
		"aud":       []string{clientID, "account"},
		"exp":       now.Add(5 * time.Minute).Unix(),
		"iat":       now.Unix(),
		"auth_time": now.Add(-time.Minute).Unix(),
		"tenant_id": tenant.String(),
		"role":      "ADMIN",
		"acr":       "1",
		"amr":       []string{"pwd"},
	}
}
