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
	"alveola/internal/device/identity/app/registry"
	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/provisioning/app/token"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// devicesOutbox — исходящая таблица модуля device/identity
// (0030201_devices_schema.sql).
const devicesOutbox = outbox.Table("devices")

// deviceUsage — справка служебной подкоманды device.
const deviceUsage = `использование:
  alveola device register --tenant <tenant_id> --serial <серийный номер> [--id <device_id>]
  alveola device resolve --id <device_id>
  alveola device token --id <device_id>`

// deviceCLI — модули device/identity и device/provisioning для служебных
// команд.
type deviceCLI struct {
	registry *registry.Service
	devices  deviceport.DeviceRegistry
	// tokens — издатель токенов устройств; nil, если
	// mqtt.device_token_secret не задан.
	tokens *token.Service
}

// deviceCmd — служебные операции над реестром устройств (R0.3.2).
//
// register заносит устройство в реестр сразу привязанным к организации —
// без кода привязки и сертификата. Это служебная операция ТЕСТОВОГО
// контура: до загрузки партии с кодами (R0.5.1), привязки по коду
// (R0.5.2) и сертификатов (R1.1.x) иначе невозможно провести показание
// тестового устройства через конвейер (R0.3.4–R0.3.10).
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
	cli, err := newDeviceCLI(pool, cfg.MQTT, clock.System{})
	if err != nil {
		return err
	}
	return runDeviceCmd(ctx, cli, args, stdout)
}

// newDeviceCLI собирает модуль: события привязки записываются в
// devices.outbox, а подписчикам их передаёт шина процесса serve
// (inproc.OutboxPublisher).
func newDeviceCLI(pool *pg.Pool, mqtt config.MQTT, clk clock.Clock) (deviceCLI, error) {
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
		devices:  deviceapp.New(pool, repo),
	}
	if secret := mqtt.DeviceTokenSecret.Reveal(); secret != "" {
		if cli.tokens, err = token.New([]byte(secret), mqtt.DeviceTokenTTL, clk); err != nil {
			return deviceCLI{}, err
		}
	}
	return cli, nil
}

func runDeviceCmd(ctx context.Context, cli deviceCLI, args []string, stdout io.Writer) error {
	switch args[0] {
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
