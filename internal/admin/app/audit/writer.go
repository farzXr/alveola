package audit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"alveola/internal/platform/clock"
)

// Sealer — шифрование ключом организации (crypto.TenantKeys): у каждой
// организации свой ключ, и его уничтожение при удалении данных делает
// персональные данные её записей нечитаемыми, не меняя самих записей
// (06-data-contracts.md, раздел 4.1, решение 1; FR-47a).
type Sealer interface {
	Seal(ctx context.Context, tenantID uuid.UUID, plaintext, aad []byte) ([]byte, error)
	Open(ctx context.Context, tenantID uuid.UUID, sealed, aad []byte) ([]byte, error)
}

// TenantNames — название организации на момент действия (10j/06,
// TenantNameLookup): снимок, а не ссылка — организация удаляется через
// 30 дней после отмены подписки (BR-20), а журнал её переживает.
type TenantNames interface {
	TenantName(ctx context.Context, tenantID uuid.UUID) (string, error)
}

// Intent — что сотрудник собирается сделать (10j/06, Intent).
type Intent struct {
	// TenantID — затронутая организация; uuid.Nil — действие уровня
	// платформы.
	TenantID   uuid.UUID
	Action     string
	TargetType string
	TargetID   string
	ReasonCode string
	// BeforeState — состояние объекта до действия (JSON).
	BeforeState json.RawMessage
	// ReasonDetail — причина, введённая сотрудником.
	ReasonDetail string
}

// Result — исход действия (10j/06, Outcome).
type Result struct {
	Outcome Outcome
	// AfterState — состояние объекта после действия (JSON).
	AfterState json.RawMessage
	// FailureReason — текст отказа.
	FailureReason string
}

// Ошибки записи журнала.
var (
	// ErrNoBegin — завершается операция, начала которой в журнале нет.
	ErrNoBegin = errors.New("audit: нет записи начала операции")
	// ErrPlatformPII — уточнение или состояние у записи уровня платформы:
	// шифровать их нечем (ключ есть только у организации), а открытым
	// текстом персональные данные в журнал не пишутся.
	ErrPlatformPII = errors.New("audit: у записи уровня платформы нет ключа для персональных данных")
)

// Связанные данные шифротекстов (crypto.TenantKeys добавляет к ним
// организацию). Название организации связано только с полем — его
// снимок переносится из записи начала в запись завершения как есть;
// состояния связаны ещё и с audit_id — шифротекст другой записи не
// откроется.
const (
	aadTenantName = "audit.audit_log.tenant_name"
	aadBefore     = "audit.audit_log.before_state_ciphertext|"
	aadAfter      = "audit.audit_log.after_state_ciphertext|"
)

// envelope — значение jsonb-колонок *_state_ciphertext: шифротекст в
// base64 и версия формата (колонки jsonb по модели данных, а значение —
// шифротекст, поэтому JSON — только оболочка).
type envelope struct {
	V  int    `json:"v"`
	CT string `json:"ct"`
}

// afterPlain — открытый текст after_state_ciphertext: состояние после
// действия и уточнения, которым нельзя быть открытыми.
type afterPlain struct {
	State         json.RawMessage `json:"state,omitempty"`
	ReasonDetail  string          `json:"reasonDetail,omitempty"`
	FailureReason string          `json:"failureReason,omitempty"`
}

// Writer — единственный компонент, пишущий журнал операторов (10j/06,
// Audit Writer): двухфазная запись (Begin → операция → Complete),
// однофазная (Record) и отклонённая попытка (Rejected). Персональные
// данные — название организации, состояния и введённые сотрудником
// тексты — шифруются ключом организации; открытые колонки содержат
// только идентификаторы и коды.
type Writer struct {
	repo   Repository
	reader Reader
	keys   Sealer
	names  TenantNames
	clock  clock.Clock
}

// NewWriter собирает запись журнала: repo — вставка ролью
// alveola_audit_writer (только INSERT), reader — чтение записи начала
// ролью alveola_audit_reader (И-9): роли записи и чтения разделены, и
// завершение операции читает её начало ролью чтения, а не правом SELECT у
// роли записи (10j/08, auditRole).
func NewWriter(repo Repository, reader Reader, keys Sealer, names TenantNames, clk clock.Clock) *Writer {
	return &Writer{repo: repo, reader: reader, keys: keys, names: names, clock: clk}
}

// Begin записывает начало операции ДО её выполнения (10j/04,
// auditFirstRule) и возвращает correlation_id для Complete.
func (w *Writer) Begin(ctx context.Context, actor Actor, in Intent) (uuid.UUID, error) {
	corr, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("audit: correlation_id: %w", err)
	}
	e, err := w.entry(ctx, actor, in, Result{}, PhaseBegin, corr)
	if err != nil {
		return uuid.Nil, err
	}
	if err := w.repo.Append(ctx, e); err != nil {
		return uuid.Nil, err
	}
	return corr, nil
}

// Complete записывает исход операции второй записью (COMPLETE) с теми же
// организацией, субъектом, действием, объектом и основанием, что у начала:
// снимок названия переносится из начала, состояние после — новое.
// Повтор завершения возвращает уже записанное завершение: исход операции
// один.
func (w *Writer) Complete(ctx context.Context, corr uuid.UUID, res Result) (uuid.UUID, error) {
	if done, ok, err := w.reader.ByCorrelation(ctx, corr, PhaseComplete); err != nil {
		return uuid.Nil, err
	} else if ok {
		return done.AuditID, nil
	}
	begin, ok, err := w.reader.ByCorrelation(ctx, corr, PhaseBegin)
	if err != nil {
		return uuid.Nil, err
	}
	if !ok {
		return uuid.Nil, fmt.Errorf("%w: %s", ErrNoBegin, corr)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("audit: audit_id: %w", err)
	}
	e := Entry{
		AuditID: id, TenantID: begin.TenantID, TenantNameCiphertext: begin.TenantNameCiphertext,
		Actor: begin.Actor, Action: begin.Action, TargetType: begin.TargetType, TargetID: begin.TargetID,
		ReasonCode: begin.ReasonCode, Phase: PhaseComplete, CorrelationID: corr, Outcome: res.Outcome,
		OccurredAt: w.clock.Now(),
	}
	if e.AfterStateCiphertext, err = w.sealAfter(ctx, e.TenantID, id, afterPlain{
		State: res.AfterState, FailureReason: res.FailureReason,
	}); err != nil {
		return uuid.Nil, err
	}
	if err := w.repo.Append(ctx, e); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// Record записывает однофазное действие (SINGLE): чтение клиентских
// данных сотрудником (CLIENT_DATA_VIEWED) — до выдачи данных.
func (w *Writer) Record(ctx context.Context, actor Actor, in Intent, res Result) (uuid.UUID, error) {
	e, err := w.entry(ctx, actor, in, res, PhaseSingle, uuid.Nil)
	if err != nil {
		return uuid.Nil, err
	}
	if err := w.repo.Append(ctx, e); err != nil {
		return uuid.Nil, err
	}
	return e.AuditID, nil
}

// Rejected записывает отклонённую попытку (SINGLE, FAILED; 10j/06,
// rejectedRule): журнал только выполненных действий не позволяет
// обнаружить сотрудника, систематически выходящего за пределы
// полномочий. Код основания — причина отказа.
func (w *Writer) Rejected(ctx context.Context, actor Actor, in Intent) (uuid.UUID, error) {
	return w.Record(ctx, actor, in, Result{Outcome: OutcomeFailed})
}

// entry собирает запись начала или однофазную запись: снимок названия
// организации и шифротексты.
func (w *Writer) entry(ctx context.Context, actor Actor, in Intent, res Result, phase Phase, corr uuid.UUID) (Entry, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Entry{}, fmt.Errorf("audit: audit_id: %w", err)
	}
	e := Entry{
		AuditID: id, TenantID: in.TenantID, Actor: actor, Action: in.Action, TargetType: in.TargetType,
		TargetID: in.TargetID, ReasonCode: in.ReasonCode, Phase: phase, CorrelationID: corr, Outcome: res.Outcome,
		OccurredAt: w.clock.Now(),
	}
	if err := e.Validate(); err != nil {
		return Entry{}, err
	}
	after := afterPlain{State: res.AfterState, ReasonDetail: in.ReasonDetail, FailureReason: res.FailureReason}
	if in.TenantID == uuid.Nil {
		if len(in.BeforeState) > 0 || len(after.State) > 0 || after.ReasonDetail != "" || after.FailureReason != "" {
			return Entry{}, ErrPlatformPII
		}
		return e, nil
	}
	name, err := w.names.TenantName(ctx, in.TenantID)
	if err != nil {
		return Entry{}, err
	}
	if e.TenantNameCiphertext, err = w.keys.Seal(ctx, in.TenantID, []byte(name), []byte(aadTenantName)); err != nil {
		return Entry{}, fmt.Errorf("audit: шифрование названия организации: %w", err)
	}
	if len(in.BeforeState) > 0 {
		if e.BeforeStateCiphertext, err = w.seal(ctx, in.TenantID, in.BeforeState, aadBefore+id.String()); err != nil {
			return Entry{}, err
		}
	}
	if e.AfterStateCiphertext, err = w.sealAfter(ctx, in.TenantID, id, after); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// sealAfter шифрует after_state; пустое состояние без уточнений — NULL.
func (w *Writer) sealAfter(ctx context.Context, tenantID, auditID uuid.UUID, a afterPlain) (json.RawMessage, error) {
	if len(a.State) == 0 && a.ReasonDetail == "" && a.FailureReason == "" {
		return nil, nil
	}
	if tenantID == uuid.Nil {
		return nil, ErrPlatformPII
	}
	plain, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("audit: состояние после действия: %w", err)
	}
	return w.seal(ctx, tenantID, plain, aadAfter+auditID.String())
}

// seal шифрует значение ключом организации и заворачивает в оболочку.
func (w *Writer) seal(ctx context.Context, tenantID uuid.UUID, plain []byte, aad string) (json.RawMessage, error) {
	ct, err := w.keys.Seal(ctx, tenantID, plain, []byte(aad))
	if err != nil {
		return nil, fmt.Errorf("audit: шифрование записи журнала: %w", err)
	}
	raw, err := json.Marshal(envelope{V: 1, CT: base64.StdEncoding.EncodeToString(ct)})
	if err != nil {
		return nil, fmt.Errorf("audit: оболочка шифротекста: %w", err)
	}
	return raw, nil
}
