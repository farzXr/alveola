// Package batch — загрузка партии устройств в реестр (R0.5.1; FR-14,
// FR-14b): каждое устройство заносится непривязанным, с новым кодом
// привязки, который возвращается вызывающему ОДИН раз — для печати на
// корпус — и хранится только в виде имитовставки с ключом
// crypto.hmac_key.
//
// На R0 партия — тестовые устройства пилота, а загрузка — служебная
// операция подкоманды alveola device import: RPC в контракте
// DeviceRegistryService у неё нет, и в port.DeviceRegistry её нет. С R1
// устройства появляются в реестре по заводским сертификатам (R1.1.x), и
// загрузка партии остаётся способом завести устройства с кодами до их
// первого включения.
package batch

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// MaxItems — устройств в одной партии. Партия вставляется одной
// транзакцией (целиком или никак), и предел ограничивает её длительность.
const MaxItems = 10000

// MAC — имитовставка кода привязки (platform/crypto.MAC).
type MAC interface {
	Sum(msg []byte) []byte
}

// Repository — запись устройств партии (исходящий порт; реализация —
// internal/device/identity/adapter/repo.DeviceRepo).
type Repository interface {
	// InsertProvisioned добавляет непривязанное устройство d и
	// имитовставку его кода в транзакции под ролью alveola_binder (И-1).
	// Занятый серийный номер — domain.ErrDuplicateSerial, занятый
	// идентификатор — domain.ErrDuplicateDevice.
	InsertProvisioned(ctx context.Context, tx pgx.Tx, d domain.Device, codeMAC []byte) error
}

// Item — устройство партии.
type Item struct {
	// Line — номер строки в файле партии: для сообщения об ошибке.
	Line   int
	Serial string
	// DeviceID — идентификатор, уже прошитый в устройство; uuid.Nil —
	// присвоить UUIDv7.
	DeviceID uuid.UUID
}

// Result — занесённое устройство и его код привязки (открытый, один
// раз).
type Result struct {
	DeviceID uuid.UUID
	Serial   string
	Code     domain.ClaimCode
}

// Service — загрузка партии.
type Service struct {
	pool   *pg.Pool
	repo   Repository
	mac    MAC
	clock  clock.Clock
	random io.Reader
}

// New возвращает сервис. mac — имитовставка с ключом crypto.hmac_key.
func New(pool *pg.Pool, repo Repository, mac MAC, clk clock.Clock) *Service {
	return &Service{pool: pool, repo: repo, mac: mac, clock: clk, random: rand.Reader}
}

// errEmpty, errTooMany — партия пуста либо больше MaxItems.
var (
	errEmpty   = errors.New("device: партия пуста")
	errTooMany = fmt.Errorf("device: в партии больше %d устройств", MaxItems)
)

// Import заносит партию в реестр одной транзакцией: при любой ошибке
// (неверный или повторный серийный номер, занятый идентификатор) не
// заносится ни одно устройство — повторная загрузка исправленного файла
// не встречает половины партии.
func (s *Service) Import(ctx context.Context, items []Item) ([]Result, error) {
	switch {
	case len(items) == 0:
		return nil, apperr.Wrap(apperr.Invalid, errEmpty)
	case len(items) > MaxItems:
		return nil, apperr.Wrap(apperr.Invalid, errTooMany)
	}
	now := s.clock.Now()
	devices := make([]domain.Device, 0, len(items))
	macs := make([][]byte, 0, len(items))
	out := make([]Result, 0, len(items))
	serials := make(map[string]int, len(items))
	ids := make(map[uuid.UUID]int, len(items))
	for _, it := range items {
		id := it.DeviceID
		if id == uuid.Nil {
			var err error
			if id, err = uuid.NewV7(); err != nil {
				return nil, fmt.Errorf("device: идентификатор устройства: %w", err)
			}
		}
		d, err := domain.NewProvisionedDevice(id, it.Serial, now)
		if err != nil {
			return nil, lineError(it.Line, "/serial_number", "серийный номер: непустой, до 64 символов, без пробелов",
				fmt.Errorf("строка %d: серийный номер %q: %w", it.Line, it.Serial, err))
		}
		if prev, dup := serials[d.Serial]; dup {
			return nil, lineError(it.Line, "/serial_number", "серийный номер повторяется в партии",
				fmt.Errorf("строка %d: серийный номер %q уже был в строке %d: %w", it.Line, d.Serial, prev, domain.ErrDuplicateSerial))
		}
		if prev, dup := ids[id]; dup {
			return nil, lineError(it.Line, "/device_id", "идентификатор повторяется в партии",
				fmt.Errorf("строка %d: идентификатор %s уже был в строке %d: %w", it.Line, id, prev, domain.ErrDuplicateDevice))
		}
		serials[d.Serial], ids[id] = it.Line, it.Line
		code, err := domain.GenerateClaimCode(s.random)
		if err != nil {
			return nil, err
		}
		devices = append(devices, d)
		macs = append(macs, s.mac.Sum(domain.ClaimMessage(id, code)))
		out = append(out, Result{DeviceID: id, Serial: d.Serial, Code: code})
	}

	// И-1 tenant-isolation.md: устройство партии заносится непривязанным
	// (tenant_id IS NULL) — под общей политикой такую строку не вставить.
	err := s.pool.InSystemTx(ctx, pg.RoleBinder, func(tx pgx.Tx) error {
		for i, d := range devices {
			if err := s.repo.InsertProvisioned(ctx, tx, d, macs[i]); err != nil {
				return fmt.Errorf("строка %d (серийный номер %q): %w", items[i].Line, d.Serial, err)
			}
		}
		return nil
	})
	if errors.Is(err, domain.ErrDuplicateSerial) || errors.Is(err, domain.ErrDuplicateDevice) {
		return nil, apperr.Wrap(apperr.Conflict, err)
	}
	if err != nil {
		return nil, fmt.Errorf("device: загрузка партии: %w", err)
	}
	return out, nil
}

// lineError — нарушение в строке партии: текст ошибки называет строку и
// значение (его читает оператор подкоманды), нарушение — поле.
func lineError(line int, field, detail string, err error) error {
	return &apperr.Error{Kind: apperr.Invalid, Err: err, Violations: []apperr.Violation{{
		Pointer: fmt.Sprintf("/%d%s", line, field), Detail: detail, Code: "invalid",
	}}}
}
