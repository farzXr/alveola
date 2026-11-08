// Package cli — служебная подкоманда device модуля device/identity
// (R0.3.2, R0.5.1, R0.5.4, R1.1.5): её запускают и монолит (alveola
// device), и выделенный сервис devices (R2.5.5) — у каждого свой источник
// организаций (Deps.Tenants) и свой пользователь базы.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"

	devicerepo "alveola/internal/device/identity/adapter/repo"
	deviceapp "alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/batch"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/registry"
	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// Outbox — исходящая таблица модуля device/identity
// (0030201_devices_schema.sql).
const Outbox = outbox.Table("devices")

// usage — справка подкоманды; PROG заменяется именем программы.
const usage = `использование:
  PROG device import --file <партия.csv> [--out <коды.csv>]
  PROG device reset-claim-code --id <device_id>
  PROG device register --tenant <tenant_id> --serial <серийный номер> [--id <device_id>]
  PROG device resolve --id <device_id>
  PROG device replay-revocations --since <RFC 3339>`

// Replayer — повтор отзывов в удостоверяющем центре (pki.Revoker модуля
// device/provisioning, R1.1.5).
type Replayer interface {
	Replay(ctx context.Context, since time.Time) (int, error)
}

// Deps — окружение подкоманды.
type Deps struct {
	Pool   *pg.Pool
	Config config.Config
	Clock  clock.Clock
	// Tenants — статус организации и пределы тарифа для register:
	// модуль tenant в процессе монолита или его gRPC у сервиса devices.
	Tenants registry.Tenants
	// Revoker — nil, если provisioning.ca_url не задан.
	Revoker Replayer
	// Prog — имя программы в справке (alveola, devices).
	Prog string
}

// commands — модуль device/identity для служебных команд.
type commands struct {
	registry *registry.Service
	devices  deviceport.DeviceRegistry
	// batch — загрузка партии (R0.5.1), binding — перевыпуск кода
	// (R0.5.4); nil, если crypto.hmac_key не задан.
	batch   *batch.Service
	binding *binding.Manager
	revoker Replayer
	usage   string
}

// Run — служебные операции над реестром устройств (R0.3.2).
//
// import заносит партию устройств непривязанными, с кодами привязки,
// хранимыми только в виде имитовставки (R0.5.1): так устройства попадают
// в реестр для привязки по коду (R0.5.2).
//
// register заносит устройство в реестр сразу привязанным к организации —
// без кода привязки и сертификата. Это служебная операция ТЕСТОВОГО
// контура (R0.3.4–R0.3.10). С R0.5.1 штатный путь устройства — import и
// привязка по коду администратором организации (R0.5.2); register
// остаётся для сквозных тестов и симулятора, которым код привязки не
// нужен, и проверяет тот же предел устройств тарифа.
//
// reset-claim-code снимает блокировку попыток и перевыпускает код
// привязки непривязанного устройства (ResetClaimCode, R0.5.4): операция
// поддержки — утерянный код, ручное снятие блокировки (в кластере —
// kubectl exec).
//
// resolve вызывает порт port.DeviceRegistry.ResolveDevice тем же путём,
// что конвейер приёма, — для ручной проверки строки И-4.
//
// replay-revocations повторяет в step-ca отзыв сертификатов, отозванных в
// реестре не раньше --since, и сохраняет новый список отзыва
// (devices.device_crl): после восстановления базы центра из резервной
// копии отзывы, сделанные позже копии, центру неизвестны
// (13-runbook.md, плейбук 4.43, шаг 2; R1.1.5). --since — момент копии.
func Run(ctx context.Context, d Deps, args []string, stdout io.Writer) error {
	help := strings.ReplaceAll(usage, "PROG", d.Prog)
	if len(args) == 0 {
		return errors.New(help)
	}
	c, err := build(d)
	if err != nil {
		return err
	}
	c.usage = help
	return c.run(ctx, args, stdout)
}

// build собирает модуль: события привязки записываются в devices.outbox,
// а подписчикам их передаёт публикатор процесса serve; отношения движка
// авторизации — туда же (R1.3.2). Загрузка партии собирается, только если
// задан ключ имитовставки crypto.hmac_key: остальным операциям он не нужен.
func build(d Deps) (commands, error) {
	events, err := inproc.OutboxPublisher(Outbox, d.Clock)
	if err != nil {
		return commands{}, err
	}
	relations, err := relation.NewWriter(Outbox, d.Clock)
	if err != nil {
		return commands{}, err
	}
	repo := devicerepo.NewDeviceRepo()
	c := commands{
		registry: registry.New(d.Pool, repo, d.Tenants, events, relations, d.Clock),
		devices:  deviceapp.New(d.Pool, repo, nil),
		revoker:  d.Revoker,
	}
	if d.Config.Crypto.HMACKey.Reveal() != "" {
		mac, err := crypto.MACFromConfig(d.Config.Crypto)
		if err != nil {
			return commands{}, err
		}
		c.batch = batch.New(d.Pool, repo, mac, d.Clock)
		// Перевыпуск кода не проверяет организаций и попыток: порт модуля
		// tenant и ограничитель ему не нужны.
		c.binding = binding.New(d.Pool, repo, nil, events, relations, mac, nil, d.Clock)
	}
	return c, nil
}

func (c commands) run(ctx context.Context, args []string, stdout io.Writer) error {
	switch args[0] {
	case "import":
		return importDevices(ctx, c.batch, c.usage, args[1:], stdout)
	case "reset-claim-code":
		fs := flag.NewFlagSet("device reset-claim-code", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		id := fs.String("id", "", "идентификатор устройства")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("device reset-claim-code: %w\n%s", err, c.usage)
		}
		deviceID, err := uuid.Parse(*id)
		if err != nil {
			return fmt.Errorf("device reset-claim-code: --id: %w", err)
		}
		if c.binding == nil {
			return errors.New("device reset-claim-code: crypto.hmac_key не задан: коды привязки хранятся только в виде имитовставки с этим ключом")
		}
		code, err := c.binding.ResetClaimCode(ctx, deviceID)
		if err != nil {
			return err
		}
		// Код показывается один раз: в базе — только его имитовставка.
		_, err = fmt.Fprintf(stdout, "device_id: %s\nclaim_code: %s\n", deviceID, code.Display())
		return err
	case "register":
		fs := flag.NewFlagSet("device register", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		tenant := fs.String("tenant", "", "организация (tenant_id)")
		serial := fs.String("serial", "", "серийный номер")
		id := fs.String("id", "", "идентификатор устройства (по умолчанию — новый UUIDv7)")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("device register: %w\n%s", err, c.usage)
		}
		tenantID, err := uuid.Parse(*tenant)
		if err != nil {
			return fmt.Errorf("device register: --tenant: %w", err)
		}
		var deviceID uuid.UUID
		if *id != "" {
			if deviceID, err = uuid.Parse(*id); err != nil {
				return fmt.Errorf("device register: --id: %w", err)
			}
		}
		d, err := c.registry.Register(ctx, registry.RegisterRequest{
			TenantID: tenantID, Serial: *serial, DeviceID: deviceID,
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "device_id: %s\ntenant_id: %s\nserial_number: %s\nstatus: %s\n"+
			"tenant_status: %s\nretention_days: %d\nbinding_generation: %d\nbound_at: %s\n",
			d.ID, d.TenantID, d.Serial, d.Status, d.TenantStatus, d.RetentionDays,
			d.BindingGeneration, d.BoundAt.Format(time.RFC3339))
		return err
	case "resolve":
		fs := flag.NewFlagSet("device resolve", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		id := fs.String("id", "", "идентификатор устройства")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("device resolve: %w\n%s", err, c.usage)
		}
		deviceID, err := uuid.Parse(*id)
		if err != nil {
			return fmt.Errorf("device resolve: --id: %w", err)
		}
		r, err := c.devices.ResolveDevice(ctx, deviceport.ResolveDeviceRequest{DeviceID: deviceID})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "valid: %t\ntenant_id: %s\nsite_id: %s\nretention_days: %d\n"+
			"binding_generation: %d\nfailure: %s\ncache_ttl_seconds: %d\n",
			r.Valid, r.TenantID, r.SiteID, r.RetentionDays, r.BindingGeneration, r.Failure, r.CacheTTLSeconds)
		return err
	case "replay-revocations":
		fs := flag.NewFlagSet("device replay-revocations", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		since := fs.String("since", "", "момент резервной копии базы step-ca (RFC 3339)")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("device replay-revocations: %w\n%s", err, c.usage)
		}
		at, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			return fmt.Errorf("device replay-revocations: --since: %w", err)
		}
		if c.revoker == nil {
			return errors.New("device replay-revocations: provisioning.ca_url не задан: повторять отзыв негде")
		}
		n, err := c.revoker.Replay(ctx, at)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "replayed: %d\nsince: %s\n", n, at.UTC().Format(time.RFC3339))
		return err
	default:
		return fmt.Errorf("device: неизвестная операция %q\n%s", args[0], c.usage)
	}
}
