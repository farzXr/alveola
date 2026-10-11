package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// allowedAlgs — алгоритмы подписи, заданные перечнем (10a/04, algRule):
// без перечня библиотека проверяет подпись алгоритмом из заголовка самого
// токена, и выбор делает отправитель (подмена на симметричный алгоритм с
// открытым ключом в роли секрета, значение «без подписи»). «none» не
// входит ни при какой настройке.
var allowedAlgs = []jose.SignatureAlgorithm{jose.RS256, jose.ES256}

// keySet — набор ключей подписи поставщика идентичности
// (oidc.KeySet) с ограничением частоты перезапроса (10a/04,
// jwksRefreshRule):
//
//   - ключи кэшируются; при неизвестном идентификаторе ключа набор
//     перезапрашивается НЕ чаще одного раза в minRefresh (5 мин):
//     идентификатор ключа задаёт отправитель токена, и поток токенов со
//     случайными идентификаторами иначе стал бы потоком запросов к
//     Keycloak до всякой аутентификации;
//   - одновременные промахи схлопываются в один запрос;
//   - при отказе перезапроса действует прежний набор.
//
// Ротация ключей при этом не страдает: Keycloak публикует новый ключ
// заранее, до начала подписи им.
type keySet struct {
	jwksURL    string
	client     *http.Client
	minRefresh time.Duration
	now        func() time.Time

	mu          sync.Mutex
	keys        []jose.JSONWebKey
	lastAttempt time.Time
	inflight    chan struct{}
}

// errKeysUnavailable — набор ключей не получен ни разу: поставщик
// идентичности недоступен. Это отказ инфраструктуры (503), а не неверный
// токен (401).
var errKeysUnavailable = errors.New("authn: набор ключей поставщика идентичности недоступен")

// fetchFailure — ячейка в контексте проверки: go-oidc оборачивает ошибку
// набора ключей через %v, и её вид теряется. keySet отмечает здесь отказ
// получения ключей, а Authenticator отличает по ней 503 от 401.
type fetchFailure struct{ err error }

type fetchFailureKey struct{}

func markUnavailable(ctx context.Context, err error) {
	if f, ok := ctx.Value(fetchFailureKey{}).(*fetchFailure); ok {
		f.err = err
	}
}

// VerifySignature проверяет подпись токена ключом из набора и возвращает
// полезную нагрузку (oidc.KeySet).
func (k *keySet) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	jws, err := jose.ParseSigned(raw, allowedAlgs)
	if err != nil {
		return nil, fmt.Errorf("authn: подпись не разбирается: %w", err)
	}
	if len(jws.Signatures) != 1 {
		return nil, errors.New("authn: ожидается ровно одна подпись")
	}
	kid := jws.Signatures[0].Header.KeyID

	if payload, ok := verifyWith(jws, k.cached(), kid); ok {
		return payload, nil
	}
	// Ключ не найден или подпись не сошлась: возможно, ключи сменились.
	if err := k.refresh(ctx); err != nil {
		if len(k.cached()) == 0 {
			markUnavailable(ctx, err)
			return nil, err
		}
	}
	if payload, ok := verifyWith(jws, k.cached(), kid); ok {
		return payload, nil
	}
	return nil, errors.New("authn: подпись не проверяется ключами поставщика")
}

func (k *keySet) cached() []jose.JSONWebKey {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.keys
}

func verifyWith(jws *jose.JSONWebSignature, keys []jose.JSONWebKey, kid string) ([]byte, bool) {
	for _, key := range keys {
		if kid != "" && key.KeyID != kid {
			continue
		}
		if key.Use != "" && key.Use != "sig" {
			continue
		}
		if payload, err := jws.Verify(key); err == nil {
			return payload, true
		}
	}
	return nil, false
}

// refresh перезапрашивает набор, если с прошлой попытки прошло не меньше
// minRefresh; одновременные вызовы ждут одного запроса.
func (k *keySet) refresh(ctx context.Context) error {
	k.mu.Lock()
	if wait := k.inflight; wait != nil {
		k.mu.Unlock()
		select {
		case <-wait:
			if len(k.cached()) == 0 {
				return errKeysUnavailable
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if !k.lastAttempt.IsZero() && k.now().Sub(k.lastAttempt) < k.minRefresh {
		k.mu.Unlock()
		if len(k.cached()) == 0 {
			return errKeysUnavailable
		}
		return nil
	}
	k.lastAttempt = k.now()
	done := make(chan struct{})
	k.inflight = done
	k.mu.Unlock()

	keys, err := k.fetch(ctx)

	k.mu.Lock()
	if err == nil {
		k.keys = keys
	}
	k.inflight = nil
	k.mu.Unlock()
	close(done)
	if err != nil {
		return fmt.Errorf("%w: %w", errKeysUnavailable, err)
	}
	return nil
}

// maxJWKSBytes — предел размера ответа JWKS.
const maxJWKSBytes = 1 << 20

func (k *keySet) fetch(ctx context.Context) ([]jose.JSONWebKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.jwksURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // тело прочитано; ошибка закрытия ничего не меняет
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("JWKS: ответ %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes))
	if err != nil {
		return nil, err
	}
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, fmt.Errorf("JWKS: %w", err)
	}
	return set.Keys, nil
}
