// Package idem — идемпотентность изменяющих операций по заголовку
// Idempotency-Key (C4 L4 10a/09-idempotency-store.puml; правило 5
// контракта; 05-api-contracts-overview.md, раздел 2.9).
//
// Повторный запрос с тем же ключом возвращает исходный результат и не
// выполняет операцию второй раз. Ключ хранилища — организация,
// пользователь и ключ клиента; метод, путь и отпечаток тела — в ЗНАЧЕНИИ
// и сверяются при захвате: тот же ключ с другим телом — 409, а не вторая
// операция (10a/09, keyCompositionRule).
package idem

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authn"
	"alveola/internal/platform/httpx"
)

// Header — заголовок ключа идемпотентности (параметр IdempotencyKey
// контракта).
const Header = "Idempotency-Key"

// Сроки (05, раздел 2.9; 10a/09, inFlightTTLRule): результат хранится
// 24 часа; отметка «выполняется» — 60 секунд (больше предельного времени
// ответа шлюза), иначе отказ обработчика блокировал бы ключ на сутки.
const (
	ResultTTL   = 24 * time.Hour
	InFlightTTL = 60 * time.Second
)

// Key — ключ хранилища (10a/09, Key). Организация обязательна в ключе:
// ключ клиента уникален лишь в пределах клиента, и без неё совпадение
// ключей двух организаций вернуло бы одной чужой сохранённый ответ.
type Key struct {
	TenantID  uuid.UUID
	UserID    uuid.UUID
	ClientKey uuid.UUID
}

// String — ключ записи в хранилище.
func (k Key) String() string {
	return "alveola:idem:" + k.TenantID.String() + ":" + k.UserID.String() + ":" + k.ClientKey.String()
}

// Fingerprint — то, с чем сверяется повтор: метод, путь и хеш тела.
type Fingerprint struct {
	Method   string
	Path     string
	BodyHash [32]byte
}

// Recorded — сохранённый ответ.
type Recorded struct {
	Status int
	Header http.Header
	Body   []byte
}

// Outcome — исход захвата ключа (10a/09, Outcome).
type Outcome int

// Исходы захвата.
const (
	// OutcomeProceed — ключ захвачен: операция выполняется.
	OutcomeProceed Outcome = iota
	// OutcomeReplay — операция уже выполнена: вернуть сохранённый ответ.
	OutcomeReplay
	// OutcomeInFlight — повтор, пока первая попытка выполняется: 409, а
	// не ожидание (ожидание держало бы соединение и превращало повтор в
	// отказ в обслуживании).
	OutcomeInFlight
	// OutcomeConflict — тот же ключ с другим методом, путём или телом.
	OutcomeConflict
)

// Store — хранилище ключей (исходящий порт; Redis — RedisStore). Ключи
// денежных операций (R3) хранятся в PostgreSQL: гарантия 24 часов при
// переключении кэша не держится, а повторное списание необратимо
// (10a/09, storageChoiceRule; 13a, раздел 11.5) — та же Store, другая
// реализация.
type Store interface {
	// Reserve атомарно захватывает ключ отметкой «выполняется» на
	// inFlight либо возвращает исход по существующей записи: Replay — с
	// сохранённым ответом.
	Reserve(ctx context.Context, k Key, fp Fingerprint, inFlight time.Duration) (Outcome, *Recorded, error)
	// Save сохраняет ответ на ttl вместо отметки «выполняется».
	Save(ctx context.Context, k Key, fp Fingerprint, r Recorded, ttl time.Duration) error
	// Release снимает отметку «выполняется»: операция не выполнена
	// (ошибка 5xx), и повтор должен пройти штатно.
	Release(ctx context.Context, k Key) error
}

// Guard — проверка ключа идемпотентности в цепочке Gateway.
type Guard struct {
	store Store
	pw    httpx.ProblemWriter
}

// New возвращает Guard.
func New(store Store, pw httpx.ProblemWriter) *Guard { return &Guard{store: store, pw: pw} }

// maxBody — предел тела, которое Guard читает для отпечатка: запросы
// клиентского API малы, а неограниченное чтение — путь к исчерпанию
// памяти до аутентификации обработчика.
const maxBody = 1 << 20

var (
	errInFlight = errors.New("idem: запрос с этим ключом ещё выполняется")
	errConflict = errors.New("idem: ключ уже использован другим запросом")
	errTooLarge = errors.New("idem: тело запроса больше 1 МиБ")
)

// replayedHeader — признак повторно отданного ответа (заголовок
// IETF-черновика Idempotency-Key): клиенту и журналу видно, что операция
// не выполнялась заново.
const replayedHeader = "Idempotent-Replayed"

// Middleware — идемпотентность изменяющих запросов. Ставится после
// аутентификации и контекста организации: захватывать ключ до выяснения
// права бессмысленно (10a, порядок обработки). Безопасные методы, запросы
// без заголовка и с ключом не в формате UUID проходят без изменений:
// обязательность заголовка и его формат проверяет разбор параметров
// операции (400).
//
// Ответ со статусом 5xx не сохраняется — ключ освобождается, и повтор
// выполняет операцию; ответ 2xx и 4xx сохраняется на 24 часа и отдаётся
// повтору как есть.
func (g *Guard) Middleware() httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw := r.Header.Get(Header)
			p, ok := authn.FromContext(r.Context())
			if raw == "" || !ok || r.Method == http.MethodGet || r.Method == http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			clientKey, err := uuid.Parse(raw)
			if err != nil {
				next.ServeHTTP(w, r)
				return
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			if err != nil {
				g.pw.Write(w, r, apperr.Wrap(apperr.BadRequest, err))
				return
			}
			if len(body) > maxBody {
				g.pw.Write(w, r, apperr.Wrap(apperr.BadRequest, errTooLarge))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			k := Key{TenantID: p.TenantID, UserID: p.UserID, ClientKey: clientKey}
			fp := Fingerprint{Method: r.Method, Path: r.URL.Path, BodyHash: sha256.Sum256(body)}

			outcome, rec, err := g.store.Reserve(r.Context(), k, fp, InFlightTTL)
			if err != nil {
				g.pw.Write(w, r, apperr.Wrap(apperr.Unavailable, fmt.Errorf("idem: захват ключа: %w", err)))
				return
			}
			switch outcome {
			case OutcomeReplay:
				replay(w, rec)
				return
			case OutcomeInFlight:
				g.pw.Write(w, r, apperr.Wrap(apperr.Conflict, errInFlight))
				return
			case OutcomeConflict:
				g.pw.Write(w, r, apperr.Wrap(apperr.Conflict, errConflict))
				return
			case OutcomeProceed:
			}
			cw := &capture{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(cw, r)
			// Результат сохраняется и тогда, когда клиент уже отключился:
			// повтор должен получить его, а не выполнить операцию снова.
			ctx := context.WithoutCancel(r.Context())
			if cw.status >= http.StatusInternalServerError {
				_ = g.store.Release(ctx, k) //nolint:errcheck // не снята — истечёт сама через InFlightTTL
				return
			}
			_ = g.store.Save(ctx, k, fp, Recorded{ //nolint:errcheck // ответ отдан; без записи повтор выполнит операцию, а отметка истечёт
				Status: cw.status, Header: storedHeaders(w.Header()), Body: cw.body.Bytes(),
			}, ResultTTL)
		})
	}
}

// storedHeaders — заголовки, которые нужны повтору: тип тела и адрес
// созданного ресурса. Куки и служебные заголовки не повторяются.
func storedHeaders(h http.Header) http.Header {
	out := http.Header{}
	for _, name := range []string{"Content-Type", "Location", "ETag"} {
		if v := h.Get(name); v != "" {
			out.Set(name, v)
		}
	}
	return out
}

func replay(w http.ResponseWriter, rec *Recorded) {
	for name, vs := range rec.Header {
		for _, v := range vs {
			w.Header().Add(name, v)
		}
	}
	w.Header().Set(replayedHeader, "true")
	w.WriteHeader(rec.Status)
	_, _ = w.Write(rec.Body) //nolint:errcheck // клиент отключился — сообщать некому
}

// capture — ResponseWriter, запоминающий код и тело ответа.
type capture struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	wrote  bool
}

func (c *capture) WriteHeader(status int) {
	if !c.wrote {
		c.status, c.wrote = status, true
	}
	c.ResponseWriter.WriteHeader(status)
}

func (c *capture) Write(b []byte) (int, error) {
	c.wrote = true
	c.body.Write(b)
	return c.ResponseWriter.Write(b)
}
