// Package commands — асинхронные команды устройствам (FR-19, FR-19a,
// US-309; C4 L4 10h/07-command-api.puml, 10h/08-command-publisher.puml;
// R1.2.3).
//
// Команда сохраняется в runtime.device_commands (PostgreSQL: она
// переживает перезапуск пода и утрату Redis — TC-FR19-02) и доставляется,
// когда устройство на связи: сразу при постановке, при переходе в «на
// связи» и с каждым признаком живости, пока есть недоставленные. Доставка —
// публикацией через HTTP API брокера (QoS 1), а не собственным клиентом
// MQTT (10h/08, BrokerPublisher). «Применена» — только по подтверждению
// устройства в devices/{device_id}/commands/ack (FR-19a). Каждая смена
// состояния — событие device.command.changed в той же транзакции:
// реестр устройств хранит запрошенное и подтверждённое значения
// интервала по нему.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/runtime/domain"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/pg"
)

// Repository — runtime.device_commands (исходящий порт; реализация —
// internal/device/runtime/adapter/repo.Commands). Методы, кроме
// PendingDevices, — в транзакции с контекстом организации (RLS).
type Repository interface {
	Insert(ctx context.Context, tx pgx.Tx, c domain.Command) error
	Update(ctx context.Context, tx pgx.Tx, c domain.Command) error
	Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Command, bool, error)
	ByIdempotencyKey(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, key string) (domain.Command, bool, error)
	// Pending — ждущие команды устройства, старые первыми, с блокировкой
	// строк до конца транзакции.
	Pending(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]domain.Command, error)
	// List — команды устройства, новые первыми, с идентификатором меньше
	// before (uuid.Nil — с начала).
	List(ctx context.Context, tx pgx.Tx, deviceID, before uuid.UUID, limit int) ([]domain.Command, error)
	// PendingDevices — устройства с недоставленными командами всех
	// организаций (засев отметок; роль alveola_runtime_seeder, И-22).
	PendingDevices(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error)
	// DeleteTenant удаляет команды организации контекста транзакции (роль
	// alveola_runtime_eraser, И-21) и возвращает их число.
	DeleteTenant(ctx context.Context, tx pgx.Tx) (int64, error)
}

// Broker — публикация в топик устройства через HTTP API брокера (10h/08,
// BrokerPublisher). delivered = false — у топика нет подписчика:
// устройство не подключено или ещё не подписалось.
type Broker interface {
	Publish(ctx context.Context, topic string, payload []byte) (delivered bool, err error)
}

// Marks — отметки «у устройства есть недоставленные команды» в
// хранилище состояний связи: по ним признак живости (каждые 30 с) решает,
// идти ли в PostgreSQL. Отметки восстановимы: при утрате хранилища их
// засевает RestoreMarks из базы.
type Marks interface {
	Mark(ctx context.Context, ids ...uuid.UUID) error
	Unmark(ctx context.Context, id uuid.UUID) error
	Marked(ctx context.Context, id uuid.UUID) (bool, error)
}

// Locator — организация и состояние связи устройства по записи хранилища
// состояний (liveness.Store.Get).
type Locator interface {
	Get(ctx context.Context, id uuid.UUID) (domain.Liveness, bool, error)
}

// Devices — реестр устройств (порт модуля device/identity): проверка
// принадлежности устройства организации до постановки (10h/07,
// DeviceOwnershipChecker) и организация устройства для подтверждения,
// если записи состояния нет.
type Devices interface {
	GetDevice(ctx context.Context, req deviceport.GetDeviceRequest) (deviceport.GetDeviceResponse, error)
	ResolveDevice(ctx context.Context, req deviceport.ResolveDeviceRequest) (deviceport.ResolveDeviceResponse, error)
}

// Deps — зависимости сервиса.
type Deps struct {
	Pool    *pg.Pool
	Repo    Repository
	Events  msgbus.Publisher
	Broker  Broker
	Marks   Marks
	Locator Locator
	Devices Devices
	Clock   clock.Clock
	Logger  *slog.Logger
}

// Service — команды устройствам.
type Service struct {
	pool    *pg.Pool
	repo    Repository
	events  msgbus.Publisher
	broker  Broker
	marks   Marks
	locator Locator
	devices Devices
	clock   clock.Clock
	logger  *slog.Logger
}

// New собирает сервис. Broker = nil — HTTP API брокера не настроен:
// команды принимаются и ждут (доставка начнётся с настройкой).
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{pool: d.Pool, repo: d.Repo, events: d.Events, broker: d.Broker, marks: d.Marks,
		locator: d.Locator, devices: d.Devices, clock: d.Clock, logger: d.Logger}
}

// CommandTopic — топик команд устройства (IssueCertificateResponse.command_topic).
func CommandTopic(id uuid.UUID) string { return "devices/" + id.String() + "/commands" }

var errNoTenant = errors.New("runtime: организация не указана")

// EnqueueCommand — port.DeviceRuntime.
func (s *Service) EnqueueCommand(ctx context.Context, req port.EnqueueCommandRequest) (port.EnqueueCommandResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.EnqueueCommandResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	if err := domain.ValidateCommand(req.Kind, req.TelemetryIntervalSec); err != nil {
		v := apperr.Violation{Pointer: "/telemetryIntervalSec", Detail: err.Error(), Code: "out-of-range"}
		if errors.Is(err, domain.ErrUnsupportedKind) {
			v = apperr.Violation{Pointer: "/kind", Detail: err.Error(), Code: "unsupported"}
		}
		return port.EnqueueCommandResponse{}, apperr.InvalidInput(v)
	}
	// Принадлежность устройства организации — до записи (10h/07): команда
	// уходит на устройство через брокер, минуя прочие проверки, и ошибка
	// здесь означала бы управление чужим устройством. Чужое и
	// несуществующее — NotFound.
	if _, err := s.devices.GetDevice(ctx, deviceport.GetDeviceRequest{TenantID: req.TenantID, DeviceID: req.DeviceID}); err != nil {
		return port.EnqueueCommandResponse{}, err
	}
	now := s.clock.Now()
	id, err := uuid.NewV7()
	if err != nil {
		return port.EnqueueCommandResponse{}, fmt.Errorf("runtime: идентификатор команды: %w", err)
	}
	cmd := domain.Command{ID: id, TenantID: req.TenantID, DeviceID: req.DeviceID, Kind: req.Kind,
		State: domain.CommandAccepted, TelemetryIntervalSec: req.TelemetryIntervalSec, RequestedBy: req.RequestedBy,
		IdempotencyKey: req.IdempotencyKey, CreatedAt: now, ExpiresAt: now.Add(domain.CommandTTL)}
	repeated := false
	err = s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		repeated = false
		if req.IdempotencyKey != "" {
			prev, ok, err := s.repo.ByIdempotencyKey(ctx, tx, req.DeviceID, req.IdempotencyKey)
			if err != nil {
				return err
			}
			if ok {
				if prev.Kind != req.Kind || prev.TelemetryIntervalSec != req.TelemetryIntervalSec {
					return apperr.Wrap(apperr.Conflict, domain.ErrIdempotencyConflict)
				}
				cmd, repeated = prev, true
				return nil
			}
		}
		pending, err := s.repo.Pending(ctx, tx, req.DeviceID)
		if err != nil {
			return err
		}
		for _, p := range pending {
			if p.Kind != req.Kind {
				continue
			}
			if err := s.save(ctx, tx, p.Supersede(), now); err != nil {
				return err
			}
		}
		if err := s.repo.Insert(ctx, tx, cmd); err != nil {
			return err
		}
		return s.publishEvent(ctx, tx, cmd, now)
	})
	if err != nil {
		return port.EnqueueCommandResponse{}, fmt.Errorf("runtime: постановка команды: %w", err)
	}
	if repeated {
		return port.EnqueueCommandResponse{Command: cmd}, nil
	}
	s.logger.InfoContext(ctx, "runtime: команда принята", "command_id", cmd.ID, "device_id", cmd.DeviceID,
		"kind", string(cmd.Kind), "telemetry_interval_sec", cmd.TelemetryIntervalSec)
	if err := s.marks.Mark(ctx, req.DeviceID); err != nil {
		// Отметка — ускорение, а не гарантия: без неё команда уйдёт при
		// следующем переходе устройства в «на связи».
		s.logger.WarnContext(ctx, "runtime: отметка недоставленной команды", "device_id", req.DeviceID, "err", err)
	}
	// Устройство на связи — доставка сразу, иначе — при подключении.
	if l, ok, err := s.locator.Get(ctx, req.DeviceID); err == nil && ok && l.Status == domain.StatusOnline {
		if err := s.dispatch(ctx, req.TenantID, req.DeviceID, false); err != nil {
			s.logger.WarnContext(ctx, "runtime: доставка команды отложена", "device_id", req.DeviceID, "err", err)
		}
		if got, err := s.get(ctx, req.TenantID, cmd.ID); err == nil {
			cmd = got
		}
	}
	return port.EnqueueCommandResponse{Command: cmd}, nil
}

// GetCommand — port.DeviceRuntime. Команда, ждавшая дольше срока,
// отмечается истёкшей при чтении: истечение вычисляется там, где команда
// нужна, а не обходом всех организаций.
func (s *Service) GetCommand(ctx context.Context, req port.GetCommandRequest) (port.GetCommandResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetCommandResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	c, err := s.get(ctx, req.TenantID, req.CommandID)
	if err != nil {
		return port.GetCommandResponse{}, err
	}
	return port.GetCommandResponse{Command: c}, nil
}

var errCommandNotFound = errors.New("runtime: команды нет")

func (s *Service) get(ctx context.Context, tenantID, id uuid.UUID) (domain.Command, error) {
	var c domain.Command
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		got, ok, err := s.repo.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.Wrap(apperr.NotFound, errCommandNotFound)
		}
		c, err = s.expire(ctx, tx, got)
		return err
	})
	return c, err
}

// expire отмечает истёкшую команду (событие — той же транзакцией).
func (s *Service) expire(ctx context.Context, tx pgx.Tx, c domain.Command) (domain.Command, error) {
	now := s.clock.Now()
	next, changed := c.Expire(now)
	if !changed {
		return c, nil
	}
	if err := s.save(ctx, tx, next, now); err != nil {
		return domain.Command{}, err
	}
	return next, nil
}

// Пределы страницы перечня команд.
const (
	defaultPage = 50
	maxPage     = 200
)

var errBadCursor = errors.New("runtime: курсор перечня команд не разбирается")

// ListCommands — port.DeviceRuntime. Курсор — идентификатор последней
// команды страницы (UUIDv7 упорядочены по времени).
func (s *Service) ListCommands(ctx context.Context, req port.ListCommandsRequest) (port.ListCommandsResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ListCommandsResponse{}, apperr.Wrap(apperr.Invalid, errNoTenant)
	}
	limit := int(req.Page.Limit)
	if limit <= 0 {
		limit = defaultPage
	}
	limit = min(limit, maxPage)
	var before uuid.UUID
	if req.Page.Cursor != "" {
		id, err := uuid.Parse(req.Page.Cursor)
		if err != nil {
			return port.ListCommandsResponse{}, apperr.Wrap(apperr.BadRequest, errBadCursor)
		}
		before = id
	}
	var out port.ListCommandsResponse
	err := s.pool.InTenantTx(ctx, req.TenantID, func(tx pgx.Tx) error {
		out = port.ListCommandsResponse{}
		list, err := s.repo.List(ctx, tx, req.DeviceID, before, limit+1)
		if err != nil {
			return err
		}
		if len(list) > limit {
			list = list[:limit]
			out.Page.NextCursor = list[limit-1].ID.String()
		}
		for _, c := range list {
			c, err := s.expire(ctx, tx, c)
			if err != nil {
				return err
			}
			out.Commands = append(out.Commands, c)
		}
		return nil
	})
	if err != nil {
		return port.ListCommandsResponse{}, fmt.Errorf("runtime: перечень команд: %w", err)
	}
	return out, nil
}

// OnDeviceSeen — признак живости устройства id: если у него есть
// отметка недоставленных команд, они доставляются (liveness.Tracker,
// каждый признак). Устройство подписывается на команды после
// подключения, и публикация до подписки брокеру некому отдать —
// следующий признак через 30 с повторит доставку.
func (s *Service) OnDeviceSeen(ctx context.Context, id uuid.UUID) error {
	marked, err := s.marks.Marked(ctx, id)
	if err != nil || !marked {
		return err
	}
	l, ok, err := s.locator.Get(ctx, id)
	if err != nil || !ok {
		return err
	}
	return s.dispatch(ctx, l.Ref.TenantID, id, false)
}

// OnDeviceOnline — устройство вернулось на связь (переход в ONLINE): ждущие
// команды доставляются, переданные, но не подтверждённые, — повторно
// (QoS 1 и идемпотентность команд: интервал 60 с дважды = один раз;
// 10h/08, qosRule): чистая сессия устройства теряет недоставленное.
func (s *Service) OnDeviceOnline(ctx context.Context, tenantID, id uuid.UUID) error {
	return s.dispatch(ctx, tenantID, id, true)
}

// dispatch доставляет команды устройства. Отметка снимается ДО чтения
// базы и ставится вновь, если недоставленные остались: постановка,
// зафиксированная после чтения, ставит отметку сама, и отметка не
// теряется ни при каком порядке.
func (s *Service) dispatch(ctx context.Context, tenantID, id uuid.UUID, republish bool) error {
	if err := s.marks.Unmark(ctx, id); err != nil {
		return err
	}
	remaining := false
	err := s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		remaining = false
		pending, err := s.repo.Pending(ctx, tx, id)
		if err != nil {
			return err
		}
		now := s.clock.Now()
		for _, c := range pending {
			c, err := s.expire(ctx, tx, c)
			if err != nil {
				return err
			}
			if !c.State.Pending() || (c.State == domain.CommandPublished && !republish) {
				continue
			}
			if s.broker == nil {
				remaining = true
				continue
			}
			payload, err := c.Message()
			if err != nil {
				return fmt.Errorf("runtime: тело команды: %w", err)
			}
			delivered, err := s.broker.Publish(ctx, CommandTopic(id), payload)
			if err != nil {
				s.logger.WarnContext(ctx, "runtime: публикация команды", "command_id", c.ID, "err", err)
				remaining = remaining || c.State == domain.CommandAccepted
				continue
			}
			if !delivered {
				// Подписчика нет — устройство ещё не подписалось.
				remaining = remaining || c.State == domain.CommandAccepted
				continue
			}
			if c.State == domain.CommandAccepted {
				c.State, c.PublishedAt = domain.CommandPublished, now
				if err := s.save(ctx, tx, c, now); err != nil {
					return err
				}
				s.logger.InfoContext(ctx, "runtime: команда передана устройству", "command_id", c.ID, "device_id", id)
			}
		}
		return nil
	})
	if err != nil || remaining {
		if mErr := s.marks.Mark(ctx, id); mErr != nil {
			err = errors.Join(err, mErr)
		}
	}
	if err != nil {
		return fmt.Errorf("runtime: доставка команд: %w", err)
	}
	return nil
}

// OnAck — подтверждение устройства id (devices/{id}/commands/ack, FR-19a).
// Команда другого устройства и неизвестная — пропускаются: устройство не
// может подтвердить чужую команду. Повтор подтверждения ничего не меняет.
func (s *Service) OnAck(ctx context.Context, id uuid.UUID, ack domain.CommandAck) error {
	tenantID, err := s.tenantOf(ctx, id)
	if err != nil || tenantID == uuid.Nil {
		return err
	}
	return s.pool.InTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		c, ok, err := s.repo.Get(ctx, tx, ack.CommandID)
		if err != nil {
			return err
		}
		if !ok || c.DeviceID != id {
			s.logger.WarnContext(ctx, "runtime: подтверждение неизвестной команды", "device_id", id, "command_id", ack.CommandID)
			return nil
		}
		now := s.clock.Now()
		next, changed := c.Apply(ack, now)
		if !changed {
			return nil
		}
		s.logger.InfoContext(ctx, "runtime: устройство подтвердило команду", "command_id", c.ID, "device_id", id,
			"state", string(next.State), "telemetry_interval_sec", next.TelemetryIntervalSec)
		return s.save(ctx, tx, next, now)
	})
}

// tenantOf — организация устройства: из записи состояния связи, иначе —
// из реестра (запись могла быть утрачена).
func (s *Service) tenantOf(ctx context.Context, id uuid.UUID) (uuid.UUID, error) {
	if l, ok, err := s.locator.Get(ctx, id); err == nil && ok && l.Ref.TenantID != uuid.Nil {
		return l.Ref.TenantID, nil
	}
	res, err := s.devices.ResolveDevice(ctx, deviceport.ResolveDeviceRequest{DeviceID: id})
	if err != nil {
		return uuid.Nil, err
	}
	if !res.Valid {
		return uuid.Nil, nil
	}
	return res.TenantID, nil
}

// RestoreMarks засевает отметки недоставленных команд из базы — после
// утраты хранилища состояний (liveness.Sweeper.Seed). И-22
// tenant-isolation.md (до R2.5.5 — часть И-8): устройства с
// недоставленными командами всех организаций, три колонки.
func (s *Service) RestoreMarks(ctx context.Context) error {
	var ids []uuid.UUID
	err := s.pool.InSystemTx(ctx, pg.RoleRuntimeSeeder, func(tx pgx.Tx) (err error) {
		ids, err = s.repo.PendingDevices(ctx, tx)
		return err
	})
	if err != nil {
		return fmt.Errorf("runtime: устройства с недоставленными командами: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	return s.marks.Mark(ctx, ids...)
}

// save сохраняет изменённую команду и публикует событие той же
// транзакцией.
func (s *Service) save(ctx context.Context, tx pgx.Tx, c domain.Command, at time.Time) error {
	if err := s.repo.Update(ctx, tx, c); err != nil {
		return err
	}
	return s.publishEvent(ctx, tx, c, at)
}

func (s *Service) publishEvent(ctx context.Context, tx pgx.Tx, c domain.Command, at time.Time) error {
	ev := port.DeviceCommandChanged{TenantID: c.TenantID, DeviceID: c.DeviceID, CommandID: c.ID, Kind: c.Kind,
		State: c.State, TelemetryIntervalSec: c.TelemetryIntervalSec, ChangedAt: msgbus.At(at)}
	if c.FailureReason != "" {
		reason := c.FailureReason
		ev.FailureReason = &reason
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("runtime: тело события команды: %w", err)
	}
	return s.events.Publish(ctx, tx, msgbus.Event{
		Topic:      port.TopicDeviceCommandChanged,
		Type:       port.EventTypeDeviceCommandChanged,
		TenantID:   c.TenantID,
		Key:        msgbus.PartitionKey(c.TenantID, c.DeviceID),
		Payload:    payload,
		OccurredAt: at,
	})
}

// PurgeTenantData — port.DeviceRuntime (FR-47, R1.5.3): команды устройствам
// организации удаляются. Отметки недоставленных в Redis (Marks) не
// трогаются: по устройству без команд доставлять нечего, и отметка
// снимается при следующей попытке доставки.
func (s *Service) PurgeTenantData(ctx context.Context, req port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.PurgeTenantDataResponse{}, apperr.New(apperr.Invalid, "runtime: не задана организация")
	}
	var n int64
	// И-21 tenant-isolation.md: удаление данных организации по заявке.
	err := s.pool.InSystemTenantTx(ctx, pg.RoleRuntimeEraser, req.TenantID, func(tx pgx.Tx) (err error) {
		n, err = s.repo.DeleteTenant(ctx, tx)
		return err
	})
	if err != nil {
		return port.PurgeTenantDataResponse{}, fmt.Errorf("runtime: удаление команд организации: %w", err)
	}
	return port.PurgeTenantDataResponse{DeletedCommands: n}, nil
}
