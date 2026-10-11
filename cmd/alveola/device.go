package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	devicerepo "alveola/internal/device/identity/adapter/repo"
	deviceapp "alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/batch"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/registry"
	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/provisioning/app/token"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// devicesOutbox — исходящая таблица модуля device/identity
// (0030201_devices_schema.sql).
const devicesOutbox = outbox.Table("devices")

// deviceUsage — справка служебной подкоманды device.
const deviceUsage = `использование:
  alveola device import --file <партия.csv> [--out <коды.csv>]
  alveola device reset-claim-code --id <device_id>
  alveola device register --tenant <tenant_id> --serial <серийный номер> [--id <device_id>]
  alveola device resolve --id <device_id>
  alveola device token --id <device_id>`

// deviceCLI — модули device/identity и device/provisioning для служебных
// команд.
type deviceCLI struct {
	registry *registry.Service
	devices  deviceport.DeviceRegistry
	// batch — загрузка партии (R0.5.1), binding — перевыпуск кода
	// (R0.5.4); nil, если crypto.hmac_key не задан.
	batch   *batch.Service
	binding *binding.Manager
	// tokens — издатель токенов устройств; nil, если
	// mqtt.device_token_secret не задан.
	tokens *token.Service
}

// deviceCmd — служебные операции над реестром устройств (R0.3.2).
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
// поддержки — утерянный код, ручное снятие блокировки. До консоли
// поддержки (R1.4) — подкомандой, которую выполняет администратор
// платформы (в кластере — kubectl exec).
//
// resolve вызывает порт port.DeviceRegistry.ResolveDevice тем же путём,
// что конвейер приёма, — для ручной проверки строки И-4.
//
// token выпускает токен для подключения устройства к брокеру (R0.3.3):
// только устройству, которое разрешается в организацию, — токен
// непривязанному устройству дал бы подключение, все показания которого
// отбрасывает конвейер.
func deviceCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(deviceUsage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	cli, err := newDeviceCLI(pool, cfg, clock.System{})
	if err != nil {
		return err
	}
	return runDeviceCmd(ctx, cli, args, stdout)
}

// newDeviceCLI собирает модуль: события привязки записываются в
// devices.outbox, а подписчикам их передаёт шина процесса serve
// (inproc.OutboxPublisher). Загрузка партии собирается, только если задан
// ключ имитовставки crypto.hmac_key: остальным операциям он не нужен.
func newDeviceCLI(pool *pg.Pool, cfg config.Config, clk clock.Clock) (deviceCLI, error) {
	events, err := inproc.OutboxPublisher(devicesOutbox, clk)
	if err != nil {
		return deviceCLI{}, err
	}
	tenants, err := newTenantOutboxService(pool, clk)
	if err != nil {
		return deviceCLI{}, err
	}
	repo := devicerepo.NewDeviceRepo()
	cli := deviceCLI{
		registry: registry.New(pool, repo, tenants, events, clk),
		devices:  deviceapp.New(pool, repo, nil),
	}
	if cfg.Crypto.HMACKey.Reveal() != "" {
		mac, err := crypto.MACFromConfig(cfg.Crypto)
		if err != nil {
			return deviceCLI{}, err
		}
		cli.batch = batch.New(pool, repo, mac, clk)
		// Перевыпуск кода не проверяет организаций и попыток: порт модуля
		// tenant и ограничитель ему не нужны.
		cli.binding = binding.New(pool, repo, nil, events, mac, nil, clk)
	}
	if secret := cfg.MQTT.DeviceTokenSecret.Reveal(); secret != "" {
		if cli.tokens, err = token.New([]byte(secret), cfg.MQTT.DeviceTokenTTL, clk); err != nil {
			return deviceCLI{}, err
		}
	}
	return cli, nil
}

func runDeviceCmd(ctx context.Context, cli deviceCLI, args []string, stdout io.Writer) error {
	switch args[0] {
	case "import":
		return importDevices(ctx, cli.batch, args[1:], stdout)
	case "reset-claim-code":
		fs := flag.NewFlagSet("device reset-claim-code", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		id := fs.String("id", "", "идентификатор устройства")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("device reset-claim-code: %w\n%s", err, deviceUsage)
		}
		deviceID, err := uuid.Parse(*id)
		if err != nil {
			return fmt.Errorf("device reset-claim-code: --id: %w", err)
		}
		if cli.binding == nil {
			return errors.New("device reset-claim-code: crypto.hmac_key не задан: коды привязки хранятся только в виде имитовставки с этим ключом")
		}
		code, err := cli.binding.ResetClaimCode(ctx, deviceID)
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
			return fmt.Errorf("device register: %w\n%s", err, deviceUsage)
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
		d, err := cli.registry.Register(ctx, registry.RegisterRequest{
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
			return fmt.Errorf("device resolve: %w\n%s", err, deviceUsage)
		}
		deviceID, err := uuid.Parse(*id)
		if err != nil {
			return fmt.Errorf("device resolve: --id: %w", err)
		}
		r, err := cli.devices.ResolveDevice(ctx, deviceport.ResolveDeviceRequest{DeviceID: deviceID})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "valid: %t\ntenant_id: %s\nsite_id: %s\nretention_days: %d\n"+
			"binding_generation: %d\nfailure: %s\ncache_ttl_seconds: %d\n",
			r.Valid, r.TenantID, r.SiteID, r.RetentionDays, r.BindingGeneration, r.Failure, r.CacheTTLSeconds)
		return err
	case "token":
		fs := flag.NewFlagSet("device token", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		id := fs.String("id", "", "идентификатор устройства")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("device token: %w\n%s", err, deviceUsage)
		}
		deviceID, err := uuid.Parse(*id)
		if err != nil {
			return fmt.Errorf("device token: --id: %w", err)
		}
		if cli.tokens == nil {
			return errors.New("device token: mqtt.device_token_secret не задан: им брокер проверяет токены устройств")
		}
		r, err := cli.devices.ResolveDevice(ctx, deviceport.ResolveDeviceRequest{DeviceID: deviceID})
		if err != nil {
			return err
		}
		if !r.Valid {
			return fmt.Errorf("device token: устройство не принимается конвейером (%s): токен не выпускается", r.Failure)
		}
		tok, err := cli.tokens.Issue(deviceID)
		if err != nil {
			return err
		}
		// Параметры подключения устройства: идентификатор клиента обязан
		// совпадать с subject токена, имя пользователя брокер не проверяет.
		_, err = fmt.Fprintf(stdout, "device_id: %s\nclient_id: %s\nusername: %s\npassword: %s\n"+
			"expires_at: %s\ntelemetry_topic: devices/%s/telemetry\nheartbeat_topic: devices/%s/heartbeat\n",
			deviceID, deviceID, deviceID, tok.Value, tok.ExpiresAt.Format(time.RFC3339), deviceID, deviceID)
		return err
	default:
		return fmt.Errorf("device: неизвестная операция %q\n%s", args[0], deviceUsage)
	}
}
