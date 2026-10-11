package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"alveola/internal/device/identity/app/batch"
)

// Колонки файла партии и файла кодов (R0.5.1).
const (
	colSerial   = "serial_number"
	colDeviceID = "device_id"
	colCode     = "claim_code"
)

// importDevices — alveola device import --file <партия.csv> [--out <коды.csv>].
//
// Файл партии — CSV в UTF-8 с заголовком: колонка serial_number
// обязательна, device_id — необязательна (идентификатор, уже прошитый в
// тестовое устройство; пусто — UUIDv7). Строки с «#» в начале и пустые
// пропускаются.
//
// Результат — CSV serial_number,device_id,claim_code: код в виде для
// печати на корпус («ABCDE-FGHJK»). Это единственное место, где код
// виден открытым: в базе — только имитовставка (FR-14b), поэтому файл
// кодов создаётся с правами 0600 и не перезаписывает существующий —
// повторная загрузка той же партии отклоняется (серийные номера заняты), а
// первый файл кодов терять нельзя. Без --out коды печатаются в stdout.
func importDevices(ctx context.Context, svc *batch.Service, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("device import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	file := fs.String("file", "", "файл партии (CSV)")
	out := fs.String("out", "", "файл кодов привязки (CSV); пусто — stdout")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("device import: %w\n%s", err, deviceUsage)
	}
	if *file == "" {
		return fmt.Errorf("device import: --file обязателен\n%s", deviceUsage)
	}
	if svc == nil {
		return errors.New("device import: crypto.hmac_key не задан: коды привязки хранятся только в виде имитовставки с этим ключом")
	}
	items, err := readBatch(*file)
	if err != nil {
		return fmt.Errorf("device import: %w", err)
	}

	// Файл кодов создаётся ДО загрузки: если его нельзя создать (уже есть,
	// нет каталога), партия не загружается и коды не теряются.
	w, closeOut := stdout, func() error { return nil }
	if *out != "" {
		f, err := os.OpenFile(filepath.Clean(*out), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("device import: файл кодов: %w", err)
		}
		w, closeOut = f, f.Close
	}
	results, err := svc.Import(ctx, items)
	if err != nil {
		_ = closeOut() //nolint:errcheck // загрузка не состоялась: файл пуст
		if *out != "" {
			_ = os.Remove(filepath.Clean(*out)) //nolint:errcheck // пустой файл кодов не нужен
		}
		return err
	}
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{colSerial, colDeviceID, colCode}) //nolint:errcheck // ошибка — в cw.Error ниже
	for _, r := range results {
		_ = cw.Write([]string{r.Serial, r.DeviceID.String(), r.Code.Display()}) //nolint:errcheck // то же
	}
	cw.Flush()
	if err := errors.Join(cw.Error(), closeOut()); err != nil {
		// Партия уже в реестре: без файла кодов устройства привязать нельзя
		// до перевыпуска кодов (alveola device reset-claim-code, R0.5.4).
		return fmt.Errorf("device import: партия загружена (%d устройств), но коды не записаны: %w", len(results), err)
	}
	if *out != "" {
		_, err := fmt.Fprintf(stdout, "загружено устройств: %d\nкоды привязки: %s\n", len(results), *out)
		return err
	}
	return nil
}

// readBatch читает файл партии.
func readBatch(path string) ([]batch.Item, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("файл партии: %w", err)
	}
	defer f.Close() //nolint:errcheck // файл только читается
	r := csv.NewReader(f)
	r.Comment = '#'
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if errors.Is(err, io.EOF) {
		return nil, errors.New("файл партии пуст: нужен заголовок со столбцом serial_number")
	}
	if err != nil {
		return nil, fmt.Errorf("файл партии: %w", err)
	}
	serialCol, idCol := -1, -1
	for i, h := range header {
		switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))) {
		case colSerial:
			serialCol = i
		case colDeviceID:
			idCol = i
		default:
			return nil, fmt.Errorf("файл партии: неизвестный столбец %q (допустимы %s, %s)", h, colSerial, colDeviceID)
		}
	}
	if serialCol < 0 {
		return nil, fmt.Errorf("файл партии: нет столбца %s", colSerial)
	}
	var items []batch.Item
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return items, nil
		}
		if err != nil {
			return nil, fmt.Errorf("файл партии: %w", err)
		}
		line, _ := r.FieldPos(0)
		if len(rec) != len(header) {
			return nil, fmt.Errorf("файл партии: строка %d: %d значений вместо %d", line, len(rec), len(header))
		}
		it := batch.Item{Line: line, Serial: rec[serialCol]}
		if idCol >= 0 && strings.TrimSpace(rec[idCol]) != "" {
			if it.DeviceID, err = uuid.Parse(strings.TrimSpace(rec[idCol])); err != nil {
				return nil, fmt.Errorf("файл партии: строка %d: device_id: %w", line, err)
			}
		}
		items = append(items, it)
	}
}
