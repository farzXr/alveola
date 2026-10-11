package audit

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Reader — чтение журнала (исходящий порт; реализация —
// internal/admin/adapter/repo.AuditReader) ролью alveola_audit_reader
// (строка И-9 реестра служебных доступов): поперёк организаций и только
// выборка.
type Reader interface {
	// Query — записи по отбору f, новые первыми, не больше f.Limit.
	Query(ctx context.Context, f Filter) ([]Entry, error)
	// ByCorrelation — запись фазы phase операции corr; false — её нет.
	ByCorrelation(ctx context.Context, corr uuid.UUID, phase Phase) (Entry, bool, error)
}

// Filter — отбор журнала (10j/07, Filter). Курсор — момент и
// идентификатор последней записи страницы (After).
type Filter struct {
	// TenantID — организация; uuid.Nil — все, включая записи уровня
	// платформы.
	TenantID uuid.UUID
	Actions  []string
	ActorID  string
	From, To time.Time
	After    *Position
	Limit    int
}

// Position — место записи в порядке журнала (occurred_at, audit_id).
type Position struct {
	OccurredAt time.Time
	AuditID    uuid.UUID
}

// View — запись журнала для сотрудника платформы: название организации
// расшифровано (пусто — запись уровня платформы либо ключ организации
// уничтожен вместе с её данными).
type View struct {
	Entry
	TenantName string
}

// Размер страницы журнала (alveola.common.v1.PageRequest).
const (
	defaultPageSize = 50
	maxPageSize     = 200
)

// ErrBadCursor — курсор страницы не выдан сервером.
var ErrBadCursor = errors.New("audit: неверный курсор страницы журнала")

// QueryService — чтение журнала операторов сотрудником платформы (10j/07,
// Audit Query API, Query). Чтение журнала организацией (QueryForTenant) —
// журнал действий организации, R2.7.1.
type QueryService struct {
	reader Reader
	keys   Sealer
	logger *slog.Logger
}

// NewQueryService собирает чтение журнала.
func NewQueryService(reader Reader, keys Sealer, logger *slog.Logger) *QueryService {
	if logger == nil {
		logger = slog.Default()
	}
	return &QueryService{reader: reader, keys: keys, logger: logger}
}

// Query — страница журнала по отбору f (курсор — cursor, пусто — первая
// страница) и курсор следующей. Название организации расшифровывается
// её ключом: ключа нет (данные организации удалены, FR-47a) — название
// пусто, запись остаётся в выдаче. Отказ расшифровки по другой причине
// (повреждённый шифротекст) — тоже пусто и предупреждение в журнал
// процесса: одна испорченная запись не должна скрывать остальные.
func (q *QueryService) Query(ctx context.Context, f Filter, cursor string) ([]View, string, error) {
	if f.Limit <= 0 {
		f.Limit = defaultPageSize
	}
	f.Limit = min(f.Limit, maxPageSize)
	if cursor != "" {
		pos, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		f.After = &pos
	}
	probe := f
	probe.Limit = f.Limit + 1
	entries, err := q.reader.Query(ctx, probe)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(entries) > f.Limit {
		entries = entries[:f.Limit]
		last := entries[len(entries)-1]
		next = encodeCursor(Position{OccurredAt: last.OccurredAt, AuditID: last.AuditID})
	}
	out := make([]View, 0, len(entries))
	for _, e := range entries {
		v := View{Entry: e}
		if e.TenantID != uuid.Nil && len(e.TenantNameCiphertext) > 0 {
			name, err := q.keys.Open(ctx, e.TenantID, e.TenantNameCiphertext, []byte(aadTenantName))
			if err != nil {
				q.logger.WarnContext(ctx, "audit: название организации записи журнала не расшифровано",
					"audit_id", e.AuditID, "err", err)
			} else {
				v.TenantName = string(name)
			}
		}
		out = append(out, v)
	}
	return out, next, nil
}

// encodeCursor — непрозрачный курсор: момент в наносекундах и
// идентификатор записи.
func encodeCursor(p Position) string {
	raw := fmt.Sprintf("%d|%s", p.OccurredAt.UnixNano(), p.AuditID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(s string) (Position, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Position{}, ErrBadCursor
	}
	ns, id, ok := strings.Cut(string(raw), "|")
	if !ok {
		return Position{}, ErrBadCursor
	}
	var n int64
	if _, err := fmt.Sscan(ns, &n); err != nil {
		return Position{}, ErrBadCursor
	}
	auditID, err := uuid.Parse(id)
	if err != nil {
		return Position{}, ErrBadCursor
	}
	return Position{OccurredAt: time.Unix(0, n).UTC(), AuditID: auditID}, nil
}
