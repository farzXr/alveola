package grpcx

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"alveola/internal/platform/apperr"
)

// Handle — метод адаптера grpcin: разобрать запрос, сверить организацию,
// вызвать порт, собрать ответ. Один шаблон на все методы всех модулей:
// правило «организация заголовка равна организации тела» не забывается ни
// в одном. tenant возвращает организацию запроса порта.
func Handle[In, Req, Resp, Out any](ctx context.Context, in In, dec func(In) (Req, error), tenant func(Req) uuid.UUID,
	call func(context.Context, Req) (Resp, error), enc func(Resp) Out) (Out, error) {
	var zero Out
	req, err := dec(in)
	if err != nil {
		return zero, err
	}
	if err := CheckTenant(ctx, tenant(req)); err != nil {
		return zero, err
	}
	resp, err := call(ctx, req)
	if err != nil {
		return zero, err
	}
	return enc(resp), nil
}

// Invoke — метод адаптера grpcclient: вызов от имени организации tenant,
// ответ в типах порта. Ошибка уже приведена к виду apperr (Dial).
func Invoke[Req, In, Reply, Resp any](ctx context.Context, tenant uuid.UUID, req Req, enc func(Req) In,
	call func(context.Context, In, ...grpc.CallOption) (Reply, error), dec func(Reply) (Resp, error)) (Resp, error) {
	var zero Resp
	reply, err := call(WithTenant(ctx, tenant), enc(req))
	if err != nil {
		return zero, err
	}
	return dec(reply)
}

// Enum — соответствие значения перечисления порта значению .proto.
// Неизвестное значение отображается в нулевое (UNSPECIFIED и пустую
// строку): его отвергает проверка модуля, как и пропущенное поле.
type Enum[P comparable, W comparable] struct {
	toWire map[P]W
	toPort map[W]P
}

// NewEnum — соответствие по таблице.
func NewEnum[P comparable, W comparable](table map[P]W) Enum[P, W] {
	e := Enum[P, W]{toWire: table, toPort: make(map[W]P, len(table))}
	for p, w := range table {
		e.toPort[w] = p
	}
	return e
}

// Wire — значение .proto.
func (e Enum[P, W]) Wire(p P) W { return e.toWire[p] }

// Port — значение порта.
func (e Enum[P, W]) Port(w W) P { return e.toPort[w] }

// WireAll — перечень значений .proto.
func (e Enum[P, W]) WireAll(ps []P) []W {
	out := make([]W, 0, len(ps))
	for _, p := range ps {
		out = append(out, e.Wire(p))
	}
	return out
}

// PortAll — перечень значений порта; не nil: пустой перечень порта и
// перечень из вызова в процессе неотличимы для вызывающего.
func (e Enum[P, W]) PortAll(ws []W) []P {
	out := make([]P, 0, len(ws))
	for _, w := range ws {
		out = append(out, e.Port(w))
	}
	return out
}

// Timestamp — момент времени; нулевой — поле не задано.
func Timestamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

// Time — момент времени; поле не задано — нулевой.
func Time(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	return ts.AsTime()
}

// IDString — идентификатор; uuid.Nil — пустая строка («не задано» в
// контрактах).
func IDString(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// IDStrings — перечень идентификаторов.
func IDStrings(ids []uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	return out
}

// ParseID — идентификатор из поля контракта; пусто — uuid.Nil, не UUID —
// BadRequest.
func ParseID(s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, apperr.Wrap(apperr.BadRequest, errors.New("идентификатор не UUID"))
	}
	return id, nil
}

// ParseIDs разбирает поля в указанные переменные; первая ошибка
// прерывает разбор. Удобен в адаптерах: у запроса обычно два-три
// идентификатора.
func ParseIDs(pairs ...IDField) error {
	for _, p := range pairs {
		id, err := ParseID(p.Value)
		if err != nil {
			return err
		}
		*p.Into = id
	}
	return nil
}

// IDField — поле контракта и переменная для него.
type IDField struct {
	Value string
	Into  *uuid.UUID
}
