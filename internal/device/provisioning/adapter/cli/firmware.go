// Package cli — служебная подкоманда firmware модуля device/provisioning
// (R1.2.1, R1.8.5): её запускают и монолит (alveola firmware), и
// выделенный сервис devices (R2.5.5).
package cli

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/csv"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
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

// usage — справка подкоманды; PROG заменяется именем программы.
const usage = `использование:
  PROG firmware publish --file <app-signed.bin>
  PROG firmware releases
  PROG firmware keys [--digests <digests.txt>]
  PROG firmware rollout start --version <MAJOR.MINOR.PATCH> [--devices <id,…>] [--batch <партия.csv>]
      [--percent <0–100>] [--max-failures <n>] [--max-failure-percent <1–100>]
      [--key-digests <digests.txt|hex,…>] [--confirm-secure-version <n>]
  PROG firmware rollout set [--percent <0–100>] [--add-devices <id,…>] [--add-batch <партия.csv>]
      [--max-failures <n> | --no-failure-limit] [--max-failure-percent <0–100>]
  PROG firmware rollout pause|resume|complete|cancel
  PROG firmware rollout status`

// maxImageFile — предел читаемого файла образа: партиция 3 МБ (R1.0.3).
const maxImageFile = domain.MaxImageSize

// Run — обновление прошивки по воздуху (R1.2.1; FR-19b, US-307):
// операции ответственного за выпуск (R1.0.3, разделы 4.5–4.8; в кластере
// — kubectl exec в под приложения). Публикация проверяет подпись образа
// открытыми ключами firmware.signing_keys_file и запрет понижения; выкат —
// по явной группе (устройство-образец, группа OTA партии) и доле парка,
// с остановкой по порогу отказов. Выкат на партию пилота (R1.8.5):
// группа — файлом партии (серийные номера), остановка — и по доле отказов,
// ключ подписи выпуска сверяется с выжженными в устройствах (digests.txt),
// повышение secure_version — только с подтверждением числом; keys —
// дайджесты ключей firmware.signing_keys_file против digests.txt.
// prog — имя программы в справке (alveola, devices).
func Run(ctx context.Context, cfg config.Config, prog string, args []string, stdout io.Writer) error {
	help := strings.ReplaceAll(usage, "PROG", prog)
	if len(args) == 0 {
		return errors.New(help)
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
	return runFirmwareCmd(ctx, svc, cfg.Firmware, help, args, stdout)
}

func runFirmwareCmd(ctx context.Context, svc *ota.Service, cfg config.Firmware, help string, args []string,
	stdout io.Writer) error {
	switch args[0] {
	case "publish":
		fs := flag.NewFlagSet("firmware publish", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		file := fs.String("file", "", "подписанный образ выпуска (app-signed.bin)")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("firmware publish: %w\n%s", err, help)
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
	case "keys":
		fs := flag.NewFlagSet("firmware keys", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		digests := fs.String("digests", "", "digests.txt партии: ключи подписи обязаны совпасть с выжженными")
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("firmware keys: %w\n%s", err, help)
		}
		trusted, err := signingKeys(cfg.SigningKeysFile)
		if err != nil {
			return err
		}
		return checkKeys(stdout, trusted, *digests)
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
			return errors.New(help)
		}
		return rolloutCmd(ctx, svc, help, args[1], args[2:], stdout)
	default:
		return fmt.Errorf("firmware: неизвестная операция %q\n%s", args[0], help)
	}
}

func rolloutCmd(ctx context.Context, svc *ota.Service, help, op string, args []string, stdout io.Writer) error {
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
		batch := fs.String("batch", "", "явная группа: файл партии CSV (serial_number[,device_id])")
		percent := fs.Int("percent", 0, "доля парка, 0–100")
		maxFailures := fs.Int("max-failures", 0, "отказов до остановки выката (по умолчанию 1; с --max-failure-percent — без предела)")
		failurePercent := fs.Int("max-failure-percent", 0, "доля отказов среди завершивших, %, выше которой выкат останавливается")
		keyDigests := fs.String("key-digests", "", "дайджесты ключей, выжженных в партии: digests.txt или hex через запятую")
		confirm := fs.Int("confirm-secure-version", 0, "подтверждение необратимого повышения secure_version: его новое значение")
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("firmware rollout start: %w\n%s", err, help)
		}
		req := ota.StartRequest{Version: *version, Percent: *percent, MaxFailures: *maxFailures,
			MaxFailurePercent: *failurePercent, ConfirmSecureVersion: *confirm}
		if req.Devices, err = deviceIDs(*devices); err != nil {
			return err
		}
		if req.Serials, err = batchSerials(*batch); err != nil {
			return err
		}
		if *keyDigests != "" {
			if req.KeyDigests, err = readKeyDigests(*keyDigests); err != nil {
				return err
			}
		}
		r, err = svc.StartRollout(ctx, req)
		if err != nil {
			return err
		}
	case "set":
		fs := flag.NewFlagSet("firmware rollout set", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		percent := fs.Int("percent", -1, "новая доля парка, 0–100")
		add := fs.String("add-devices", "", "пополнить явную группу: device_id через запятую")
		addBatch := fs.String("add-batch", "", "пополнить явную группу: файл партии CSV")
		maxFailures := fs.Int("max-failures", 0, "новый порог отказов")
		noFailureLimit := fs.Bool("no-failure-limit", false, "снять порог отказов: выкат останавливает только порог доли")
		failurePercent := fs.Int("max-failure-percent", -1, "новый порог доли отказов, % (0 — снять)")
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("firmware rollout set: %w\n%s", err, help)
		}
		var c ota.Change
		if *percent >= 0 {
			c.Percent = percent
		}
		if *maxFailures > 0 {
			c.MaxFailures = maxFailures
		}
		if *noFailureLimit {
			if *maxFailures > 0 {
				return fmt.Errorf("firmware rollout set: --max-failures и --no-failure-limit взаимоисключающие\n%s", help)
			}
			none := domain.NoFailureLimit
			c.MaxFailures = &none
		}
		if *failurePercent >= 0 {
			c.MaxFailurePercent = failurePercent
		}
		if c.AddDevices, err = deviceIDs(*add); err != nil {
			return err
		}
		if c.AddSerials, err = batchSerials(*addBatch); err != nil {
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
		return fmt.Errorf("firmware rollout: неизвестная операция %q\n%s", op, help)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "rollout_id: %s\nstate: %s\npercent: %d\nmax_failures: %s\nmax_failure_percent: %s\n",
		r.ID, r.State, r.Percent, failureLimit(r.MaxFailures), percentLimit(r.MaxFailurePercent))
	return err
}

// failureLimit — абсолютный порог для вывода; «-» — не задан.
func failureLimit(n int) string {
	if n == domain.NoFailureLimit {
		return "-"
	}
	return strconv.Itoa(n)
}

// percentLimit — порог доли для вывода; «-» — не задан.
func percentLimit(p int) string {
	if p == 0 {
		return "-"
	}
	return strconv.Itoa(p)
}

// batchSerials — серийные номера файла партии (R1.8.5): CSV с заголовком,
// колонка serial_number обязательна — тот же файл, что принимает
// device import (R0.3.1), без кодов привязки. Пустой путь — нет номеров.
func batchSerials(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("firmware: файл партии: %w", err)
	}
	defer f.Close() //nolint:errcheck // файл только читается
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("firmware: файл партии %s: %w", path, err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("firmware: файл партии %s пуст", path)
	}
	col := slices.Index(rows[0], "serial_number")
	if col < 0 {
		return nil, fmt.Errorf("firmware: файл партии %s: нет колонки serial_number", path)
	}
	var out []string
	for i, row := range rows[1:] {
		if col >= len(row) || strings.TrimSpace(row[col]) == "" {
			if len(strings.Join(row, "")) == 0 {
				continue
			}
			return nil, fmt.Errorf("firmware: файл партии %s, строка %d: пустой serial_number", path, i+2)
		}
		if serial := strings.TrimSpace(row[col]); !slices.Contains(out, serial) {
			out = append(out, serial)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("firmware: файл партии %s: ни одного устройства", path)
	}
	return out, nil
}

// readKeyDigests — дайджесты выжженных ключей: файл digests.txt выпуска
// подготовки партии (R1.0.3, раздел 4.5) либо перечень hex через запятую.
func readKeyDigests(arg string) ([]string, error) {
	text := arg
	if data, err := os.ReadFile(filepath.Clean(arg)); err == nil {
		text = string(data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("firmware: дайджесты ключей: %w", err)
	}
	return domain.ParseKeyDigests(text)
}

// checkKeys — дайджесты открытых ключей подписи (как в eFuse,
// SECURE_BOOT_DIGESTn); с digests — сверка с выжженными в партии: набор
// обязан совпасть. Ключ, которого нет в устройствах, сервер принял бы, а
// загрузчик — нет; выжженный ключ, которого нет у сервера, не дал бы
// опубликовать выпуск, подписанный им (резервный ключ 1, R1.0.3, раздел
// 4.6.2).
func checkKeys(w io.Writer, trusted []*rsa.PublicKey, digestsFile string) error {
	have := make([]string, 0, len(trusted))
	for i, k := range trusted {
		d, err := domain.KeyDigest(k)
		if err != nil {
			return err
		}
		have = append(have, d)
		if _, err := fmt.Fprintf(w, "key %d: %s\n", i, d); err != nil {
			return err
		}
	}
	if digestsFile == "" {
		return nil
	}
	burned, err := readKeyDigests(digestsFile)
	if err != nil {
		return err
	}
	var problems []string
	for _, d := range have {
		if !slices.Contains(burned, d) {
			problems = append(problems, "ключ сервера не выжжен в партии: "+d)
		}
	}
	for _, d := range burned {
		if !slices.Contains(have, d) {
			problems = append(problems, "выжженного ключа нет в firmware.signing_keys_file: "+d)
		}
	}
	if len(problems) > 0 {
		return errors.New("firmware keys: " + strings.Join(problems, "; "))
	}
	_, err = fmt.Fprintln(w, "ключи подписи совпадают с выжженными в партии")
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
	if _, err := fmt.Fprintf(w, "rollout_id: %s\nversion: %s\nsecure_version: %d (выкачено: %d)\nstate: %s\n"+
		"pause_reason: %s\npercent: %d\ngroup: %d\nfailures: %d/%s\nmax_failure_percent: %s\n", st.Rollout.ID,
		st.Release.Version, st.Release.SecureVersion, st.BaselineSecureVersion, st.Rollout.State, reason,
		st.Rollout.Percent, st.GroupSize, st.Failures, failureLimit(st.Rollout.MaxFailures),
		percentLimit(st.Rollout.MaxFailurePercent)); err != nil {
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
