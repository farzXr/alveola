// Команда devicesim — тестовое устройство без железа (R0.3.10): публикует
// показания и признак живости в слушатель устройств EMQX по токену
// тестового контура.
//
//	alveola device token --id <device_id> > token.out
//	go run ./test/devicesim -broker mqtt://localhost:1883 -token-file token.out -scenario exceed -count 3
//
// Параметры — devicesim -h. Остановка — Ctrl+C или по -count.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/google/uuid"

	"alveola/test/devicesim/sim"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "devicesim:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("devicesim", flag.ContinueOnError)
	broker := fs.String("broker", "mqtt://localhost:1883", "слушатель устройств EMQX")
	tokenFile := fs.String("token-file", "", "вывод alveola device token (device_id и password)")
	deviceID := fs.String("device", "", "device_id (если нет -token-file)")
	token := fs.String("token", os.Getenv("DEVICESIM_TOKEN"), "токен устройства (если нет -token-file; по умолчанию — DEVICESIM_TOKEN)")
	interval := fs.Duration("interval", sim.DefaultInterval, "интервал показаний (FR-18: 10s…1h)")
	heartbeat := fs.Duration("heartbeat", sim.HeartbeatPeriod, "период признака живости (FR-18a: 30s)")
	scenario := fs.String("scenario", string(sim.ScenarioNormal), "сценарий значений: normal или exceed")
	count := fs.Int("count", 0, "показаний до остановки; 0 — без предела")
	firmware := fs.String("firmware", "devicesim-0.1.0", "значение firmware_version")
	if err := fs.Parse(args); err != nil {
		return err
	}

	s, err := sim.ParseScenario(*scenario)
	if err != nil {
		return err
	}
	if *interval < sim.MinInterval || *interval > sim.MaxInterval {
		return fmt.Errorf("-interval %v: FR-18 допускает от %v до %v", *interval, sim.MinInterval, sim.MaxInterval)
	}
	cfg := sim.Config{
		BrokerURL: *broker, Interval: *interval, HeartbeatInterval: *heartbeat,
		Scenario: s, Count: *count, FirmwareVersion: *firmware,
		Logger: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}
	switch {
	case *tokenFile != "":
		f, err := os.Open(*tokenFile)
		if err != nil {
			return err
		}
		creds, err := sim.ParseTokenOutput(f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		cfg.DeviceID, cfg.Token = creds.DeviceID, creds.Token
	case *deviceID != "" && *token != "":
		id, err := uuid.Parse(strings.TrimSpace(*deviceID))
		if err != nil {
			return fmt.Errorf("-device: %w", err)
		}
		cfg.DeviceID, cfg.Token = id, *token
	default:
		return errors.New("нужен -token-file либо -device и -token")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stats, err := sim.Run(ctx, cfg)
	cfg.Logger.Info("остановка", "telemetry", stats.Telemetry, "heartbeats", stats.Heartbeats)
	return err
}
