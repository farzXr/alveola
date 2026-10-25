// Command fakeoidc — издатель OIDC-токенов для учебного кластера политики
// допуска (R1.8.1, scripts/test-admission.sh). Повторяет две стороны
// GitHub Actions, нужные проверке федерации раннера с кластером (M-65):
//
//   - издатель (issuer): /.well-known/openid-configuration и /jwks — их
//     читает API-сервер Kubernetes с флагами --oidc-*;
//   - выдача токена заданию: GET /token?audience=… с заголовком
//     «Authorization: bearer <ACTIONS_ID_TOKEN_REQUEST_TOKEN>» и ответом
//     {"count":1,"value":"<JWT>"} — как ACTIONS_ID_TOKEN_REQUEST_URL, его
//     вызывает scripts/ci-kube-token.sh.
//
// Ключи и сертификат TLS порождаются при запуске; корень TLS пишется в
// <dir>/ca.crt — его монтируют API-серверу (--oidc-ca-file) и передают curl
// (CURL_CA_BUNDLE). Файл <dir>/ready появляется, когда сервер слушает.
package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	addr := flag.String("addr", "0.0.0.0:5056", "адрес HTTPS")
	dir := flag.String("dir", "", "каталог для ca.crt и ready")
	issuer := flag.String("issuer", "", "URL издателя (iss), например https://host.k3d.internal:5056")
	hosts := flag.String("hosts", "host.k3d.internal,localhost,127.0.0.1", "имена и адреса сертификата TLS")
	subject := flag.String("subject", "repo:example/alveola:environment:staging", "утверждение sub токена")
	requestToken := flag.String("request-token", "", "ключ запроса токена (ACTIONS_ID_TOKEN_REQUEST_TOKEN)")
	ttl := flag.Duration("ttl", 5*time.Minute, "срок токена")
	flag.Parse()
	if *dir == "" || *issuer == "" || *requestToken == "" {
		log.Fatal("нужны -dir, -issuer и -request-token")
	}

	tlsCert, caPEM, err := serverCertificate(strings.Split(*hosts, ","))
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*dir, "ca.crt"), caPEM, 0o600); err != nil {
		log.Fatal(err)
	}
	signer, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}
	kid := keyID(&signer.PublicKey)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                                *issuer,
			"jwks_uri":                              *issuer + "/jwks",
			"response_types_supported":              []string{"id_token"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		pub := signer.PublicKey
		writeJSON(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": kid,
			"n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "bearer "+*requestToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		audience := r.URL.Query().Get("audience")
		if audience == "" {
			http.Error(w, "audience required", http.StatusBadRequest)
			return
		}
		now := time.Now()
		token, err := signJWT(signer, kid, map[string]any{
			"iss": *issuer, "aud": audience, "sub": *subject,
			"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(*ttl).Unix(),
			"repository": "example/alveola", "ref": "refs/heads/main",
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"count": 1, "value": token})
	})

	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*dir, "ready"), []byte(*issuer+"\n"), 0o600); err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{tlsCert}, MinVersion: tls.VersionTLS12},
	}
	log.Printf("fakeoidc: %s, издатель %s", *addr, *issuer)
	log.Fatal(srv.ServeTLS(ln, "", ""))
}

// serverCertificate порождает корень и сертификат сервера на hosts.
func serverCertificate(hosts []string) (tls.Certificate, []byte, error) {
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "fakeoidc test root"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: hosts[0]},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caTmpl, &key.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	cert := tls.Certificate{Certificate: [][]byte{der, caDER}, PrivateKey: key}
	return cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), nil
}

func keyID(pub *rsa.PublicKey) string {
	sum := sha256.Sum256(x509.MarshalPKCS1PublicKey(pub))
	return b64(sum[:8])
}

func signJWT(key *rsa.PrivateKey, kid string, claims map[string]any) (string, error) {
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	input := b64(header) + "." + b64(payload)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("подпись токена: %w", err)
	}
	return input + "." + b64(sig), nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("fakeoidc: ответ: %v", err)
	}
}
