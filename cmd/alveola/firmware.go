package main

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"

	provisioningrepo "alveola/internal/device/provisioning/adapter/repo"
	"alveola/internal/device/provisioning/app/ota"
	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/pg"
)

// firmwareUsage — справка служебной подкоманды firmware.
const firmwareUsage = `использование:
  alveola firmware publish --file <app-signed.bin>
  alveola firmware releases
  alveola firmware rollout start --version <MAJOR.MINOR.PATCH> [--devices <id,…>] [--percent <0–100>] [--max-failures <n>]
  alveola firmware rollout set [--percent <0–100>] [--add-devices <id,…>] [--max-failures <n>]
  alveola firmware rollout pause|resume|complete|cancel
  alveola firmware rollout status`

// maxImageFile — предел читаемого файла образа: партиция 3 МБ (R1.0.3).
const maxImageFile = domain.MaxImageSize

// firmwareCmd — обновление прошивки по воздуху (R1.2.1; FR-19b, US-307):
// операции ответственного за выпуск (R1.0.3, разделы 4.5–4.8; в кластере
// — kubectl exec в под приложения). Публикация проверяет подпись образа
// открытыми ключами firmware.signing_keys_file и запрет понижения; выкат —
// по явной группе (устройство-образец, группа OTA партии) и доле парка,
// с остановкой по порогу отказов (R1.8.5 — выкат на партии пилота).
func firmwareCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(firmwareUsage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.Firmware.Bucket == "" {
		return errors.New("firmware: firmware.bucket не задан: сервер OTA выключен")
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	bucket, err := objectstore.Open(cfg.ObjectStore, cfg.Firmware.Bucket)
	if err != nil {
		return err
	}
	svc := ota.New(pool, provisioningrepo.Firmware{}, bucket, cfg.Firmware.MaxAttempts, clock.System{}, nil)
	return runFirmwareCmd(ctx, svc, cfg.Firmware, args, stdout)
}

func runFirmwareCmd(ctx context.Context, svc *ota.Service, cfg config.Firmware, args []string, stdout io.Writer) error {
	switch args[0] {
	case "publish":
		fs := flag.NewFlagSet("firmware publish", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		file := fs.String("file", "", "подписанный образ выпуска (app-signed.bin)")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("firmware publish: %w\n%s", err, firmwareUsage)
		}
		trusted, err := signingKeys(cfg.SigningKeysFile)
		if err != nil {
			return err
		}
		img, err := readImage(*file)
		if err != nil {
			return err
		}
		r, err := svc.Publish(ctx, img, trusted)
		if err != nil {
			return err
		}
		return printRelease(stdout, r)
	case "releases":
		releases, err := svc.Releases(ctx)
		if err != nil {
			return err
		}
		for _, r := range releases {
			if _, err := fmt.Fprintf(stdout, "%s\tsecure_version=%d\t%s\t%d байт\n", r.Version, r.SecureVersion,
				r.ID, r.Size); err != nil {
				return err
			}
		}
		return nil
	case "rollout":
		if len(args) < 2 {
			return errors.New(firmwareUsage)
		}
		return rolloutCmd(ctx, svc, args[1], args[2:], stdout)
	default:
		return fmt.Errorf("firmware: неизвестная операция %q\n%s", args[0], firmwareUsage)
	}
}

func rolloutCmd(ctx context.Context, svc *ota.Service, op string, args []string, stdout io.Writer) error {
	var (
		r   domain.Rollout
		err error
	)
	switch op {
	case "start":
		fs := flag.NewFlagSet("firmware rollout start", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		version := fs.String("version", "", "версия опубликованного выпуска")
		devices := fs.String("devices", "", "явная группа: device_id через запятую")
		percent := fs.Int("percent", 0, "доля парка, 0–100")
		maxFailures := fs.Int("max-failures", ota.DefaultMaxFailures, "отказов до остановки выката")
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("firmware rollout start: %w\n%s", err, firmwareUsage)
		}
		ids, err := deviceIDs(*devices)
		if err != nil {
			return err
		}
		r, err = svc.StartRollout(ctx, ota.StartRequest{Version: *version, Devices: ids, Percent: *percent,
			MaxFailures: *maxFailures})
		if err != nil {
			return err
		}
	case "set":
		fs := flag.NewFlagSet("firmware rollout set", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		percent := fs.Int("percent", -1, "новая доля парка, 0–100")
		add := fs.String("add-devices", "", "пополнить явную группу: device_id через запятую")
		maxFailures := fs.Int("max-failures", 0, "новый порог отказов")
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("firmware rollout set: %w\n%s", err, firmwareUsage)
		}
		var c ota.Change
		if *percent >= 0 {
			c.Percent = percent
		}
		if *maxFailures > 0 {
			c.MaxFailures = maxFailures
		}
		if c.AddDevices, err = deviceIDs(*add); err != nil {
			return err
		}
		r, err = svc.ChangeRollout(ctx, c)
	case "pause":
		r, err = svc.ChangeRollout(ctx, ota.Change{State: domain.RolloutPaused})
	case "resume":
		r, err = svc.ChangeRollout(ctx, ota.Change{State: domain.RolloutRunning})
	case "complete":
		r, err = svc.ChangeRollout(ctx, ota.Change{State: domain.RolloutCompleted})
	case "cancel":
		r, err = svc.ChangeRollout(ctx, ota.Change{State: domain.RolloutCancelled})
	case "status":
		st, err := svc.RolloutStatus(ctx)
		if err != nil {
			return err
		}
		return printStatus(stdout, st)
	default:
		return fmt.Errorf("firmware rollout: неизвестная операция %q\n%s", op, firmwareUsage)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "rollout_id: %s\nstate: %s\npercent: %d\nmax_failures: %d\n", r.ID, r.State,
		r.Percent, r.MaxFailures)
	return err
}

// signingKeys — открытые ключи RSA-3072 подписи выпусков из PEM-файла
// (sb-pub-0.pem и sb-pub-1.pem подряд; R1.0.3, раздел 4.5.1).
func signingKeys(path string) ([]*rsa.PublicKey, error) {
	if path == "" {
		return nil, errors.New("firmware publish: firmware.signing_keys_file не задан: подпись образа нечем проверить")
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("firmware.signing_keys_file: %w", err)
	}
	var keys []*rsa.PublicKey
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			break
		}
		pub, err := x509.ParsePKIXPublicKey(b.Bytes)
		if err != nil {
			return nil, fmt.Errorf("firmware.signing_keys_file: %w", err)
		}
		k, ok := pub.(*rsa.PublicKey)
		if !ok || k.N.BitLen() != 3072 {
			return nil, errors.New("firmware.signing_keys_file: ожидаются открытые ключи RSA-3072 (Secure Boot v2)")
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, errors.New("firmware.signing_keys_file: нет ни одного ключа PEM")
	}
	return keys, nil
}

func readImage(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("firmware publish: --file обязателен")
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("firmware publish: %w", err)
	}
	defer f.Close() //nolint:errcheck // файл только читается
	img, err := io.ReadAll(io.LimitReader(f, maxImageFile+1))
	if err != nil {
		return nil, fmt.Errorf("firmware publish: %w", err)
	}
	if len(img) > maxImageFile {
		return nil, fmt.Errorf("firmware publish: образ больше партиции (%d байт)", maxImageFile)
	}
	return img, nil
}

// deviceIDs — перечень device_id через запятую; пусто — нет устройств.
func deviceIDs(s string) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		id, err := uuid.Parse(part)
		if err != nil {
			return nil, fmt.Errorf("firmware: устройство %q: %w", part, err)
		}
		out = append(out, id)
	}
	return out, nil
}

func printRelease(w io.Writer, r domain.Release) error {
	_, err := fmt.Fprintf(w, "release_id: %s\nversion: %s\nsecure_version: %d\nsha256: %s\nsize_bytes: %d\n"+
		"signer_key_digest: %s\nobject_key: %s\n", r.ID, r.Version, r.SecureVersion, r.SHA256, r.Size,
		r.SignerKeyDigest, r.ObjectKey)
	return err
}

func printStatus(w io.Writer, st ota.Status) error {
	reason := string(st.Rollout.PauseReason)
	if reason == "" {
		reason = "-"
	}
	if _, err := fmt.Fprintf(w, "rollout_id: %s\nversion: %s\nstate: %s\npause_reason: %s\npercent: %d\n"+
		"group: %d\nfailures: %d/%d\n", st.Rollout.ID, st.Release.Version, st.Rollout.State, reason,
		st.Rollout.Percent, st.GroupSize, st.Failures, st.Rollout.MaxFailures); err != nil {
		return err
	}
	states := make([]string, 0, len(st.Devices))
	for s := range st.Devices {
		states = append(states, string(s))
	}
	sort.Strings(states)
	for _, s := range states {
		if _, err := fmt.Fprintf(w, "devices.%s: %d\n", s, st.Devices[domain.UpdateState(s)]); err != nil {
			return err
		}
	}
	return nil
}
