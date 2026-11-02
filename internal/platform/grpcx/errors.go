package grpcx

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"alveola/internal/platform/apperr"
)

// errorDomain — домен ErrorInfo: по нему клиент отличает ошибку нашего
// сервера от статуса, который выставили grpc-go или прокси сетки.
const errorDomain = "alveola"

// Ключи ErrorInfo.Metadata.
const (
	metaDetail  = "detail"
	metaPayload = "payload"
)

// internalMessage — сообщение статуса Internal: причина остаётся в журнале
// вызываемого сервиса и не уходит вызывающему.
const internalMessage = "внутренняя ошибка сервиса"

// payload — поля apperr.Error, которые Gateway отображает в тело ответа:
// без них сетевой вызов менял бы ответ клиенту по сравнению с вызовом в
// процессе (перечень нарушений, предел, заголовки 429).
type payload struct {
	Violations []violation   `json:"violations,omitempty"`
	Quota      *apperr.Quota `json:"quota,omitempty"`
	RateLimit  *rateLimit    `json:"rate_limit,omitempty"`
	Window     *window       `json:"window,omitempty"`
	References []reference   `json:"references,omitempty"`
}

type violation struct {
	Pointer string `json:"pointer,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Code    string `json:"code,omitempty"`
}

type reference struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type rateLimit struct {
	Limit      int       `json:"limit"`
	Remaining  int       `json:"remaining"`
	ResetAt    time.Time `json:"reset_at"`
	RetryAfter int64     `json:"retry_after_ms"`
}

type window struct {
	AllowedResolution string `json:"allowed_resolution"`
	MaxWindow         int64  `json:"max_window_ms"`
}

// ToStatus — ошибка порта как статус gRPC: код из таблицы apperr
// (00-conventions.md, раздел 8), вид и поля — в ErrorInfo.
func ToStatus(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "вызов отменён")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "истёк срок вызова")
	}
	kind := apperr.KindOf(err)
	msg := err.Error()
	if kind == apperr.Internal {
		msg = internalMessage
	}
	st := status.New(kind.GRPCCode(), msg)
	info := &errdetails.ErrorInfo{Reason: kind.String(), Domain: errorDomain, Metadata: metadataOf(err)}
	if withInfo, derr := st.WithDetails(info); derr == nil {
		st = withInfo
	}
	return st.Err()
}

// metadataOf — поля ошибки для ErrorInfo; у NotFound и Internal пояснений
// нет: ответ для чужого и несуществующего ресурса обязан совпадать.
func metadataOf(err error) map[string]string {
	kind := apperr.KindOf(err)
	if kind == apperr.Internal || kind == apperr.NotFound {
		return nil
	}
	meta := map[string]string{}
	if d := apperr.DetailOf(err); d != "" {
		meta[metaDetail] = d
	}
	var p payload
	for _, v := range apperr.ViolationsOf(err) {
		p.Violations = append(p.Violations, violation{Pointer: v.Pointer, Detail: v.Detail, Code: v.Code})
	}
	if q, ok := apperr.QuotaOf(err); ok {
		p.Quota = &q
	}
	if r, ok := apperr.RateLimitOf(err); ok {
		p.RateLimit = &rateLimit{Limit: r.Limit, Remaining: r.Remaining, ResetAt: r.ResetAt,
			RetryAfter: r.RetryAfter.Milliseconds()}
	}
	if w, ok := apperr.WindowOf(err); ok {
		p.Window = &window{AllowedResolution: w.AllowedResolution, MaxWindow: w.MaxWindow.Milliseconds()}
	}
	if refs, ok := apperr.ReferencesOf(err); ok {
		for _, r := range refs {
			p.References = append(p.References, reference{Type: r.Type, ID: r.ID})
		}
	}
	if b, jerr := json.Marshal(p); jerr == nil && string(b) != "{}" {
		meta[metaPayload] = string(b)
	}
	return meta
}

// FromStatus — статус вызова как ошибка порта: вид и поля те же, что
// вернул бы модуль в процессе. Статус без ErrorInfo (сбой транспорта,
// ответ прокси) получает вид по коду: недоступность и истёкший срок —
// Unavailable (503 с повтором у клиента, а не 500).
func FromStatus(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return apperr.Wrap(apperr.Unavailable, err)
	}
	if st.Code() == codes.Canceled {
		return context.Canceled
	}
	for _, d := range st.Details() {
		info, ok := d.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != errorDomain {
			continue
		}
		if kind, ok := apperr.KindByName(info.GetReason()); ok {
			return decode(kind, st.Message(), info.GetMetadata())
		}
	}
	return &apperr.Error{Kind: kindOfCode(st.Code()), Err: errors.New(st.Message())}
}

func decode(kind apperr.Kind, msg string, meta map[string]string) error {
	e := &apperr.Error{Kind: kind, Err: errors.New(msg), Detail: meta[metaDetail]}
	raw, ok := meta[metaPayload]
	if !ok {
		return e
	}
	var p payload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return e
	}
	for _, v := range p.Violations {
		e.Violations = append(e.Violations, apperr.Violation{Pointer: v.Pointer, Detail: v.Detail, Code: v.Code})
	}
	e.Quota = p.Quota
	if r := p.RateLimit; r != nil {
		e.RateLimit = &apperr.RateLimit{Limit: r.Limit, Remaining: r.Remaining, ResetAt: r.ResetAt,
			RetryAfter: time.Duration(r.RetryAfter) * time.Millisecond}
	}
	if w := p.Window; w != nil {
		e.Window = &apperr.Window{AllowedResolution: w.AllowedResolution,
			MaxWindow: time.Duration(w.MaxWindow) * time.Millisecond}
	}
	for _, r := range p.References {
		e.References = append(e.References, apperr.Reference{Type: r.Type, ID: r.ID})
	}
	return e
}

// kindOfCode — вид статуса без ErrorInfo.
func kindOfCode(c codes.Code) apperr.Kind {
	switch c {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
		return apperr.Unavailable
	case codes.NotFound:
		return apperr.NotFound
	case codes.InvalidArgument:
		return apperr.BadRequest
	case codes.PermissionDenied:
		// RBAC сетки отвечает разрывом либо этим кодом: вызов не дошёл до
		// сервиса, для клиента это недоступность, а не запрет.
		return apperr.Unavailable
	case codes.OK, codes.Canceled, codes.Unknown, codes.AlreadyExists, codes.FailedPrecondition,
		codes.Aborted, codes.OutOfRange, codes.Unimplemented, codes.Internal, codes.DataLoss,
		codes.Unauthenticated:
		return apperr.Internal
	}
	return apperr.Internal
}
