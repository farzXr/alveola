// Package ota — сервер обновления прошивки по воздуху (FR-19b, US-307;
// решение ОВ-10, R1.0.3, разделы 4.5–4.8; R1.2.1).
//
// Публикация (alveola firmware publish): образ app-signed.bin проверяется
// (формат ESP-IDF для ESP32-S3, подпись Secure Boot v2 доверенным ключом,
// версия и secure_version из самого образа), запрет понижения — версия
// выше каждой опубликованной; образ ложится в объектное хранилище,
// сведения — в devices.firmware_releases.
//
// Выкат (alveola firmware rollout …): один активный выкат выпуска на
// явную группу устройств и долю парка; останавливается вручную либо сам —
// по порогу отказов. Устройство раз в несколько часов и после каждого
// подключения спрашивает точку входа устройств (mTLS операционным
// сертификатом), есть ли обновление для его версии, скачивает образ оттуда
// же и сообщает результат.
//
// Порта в .proto у сервера OTA нет: подкоманды и точка входа устройств —
// адаптеры того же модуля и вызывают сервис напрямую (00-conventions.md,
// раздел 2.2).
package ota

import (
	"bytes"
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// Repository — таблицы обновления прошивки (исходящий порт; реализация —
// internal/device/provisioning/adapter/repo.Firmware). Все методы — в
// транзакции под ролью alveola_provisioner (И-10).
type Repository interface {
	LockPublish(ctx context.Context, tx pgx.Tx) error
	Releases(ctx context.Context, tx pgx.Tx) ([]domain.Release, error)
	Release(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Release, bool, error)
	ReleaseByVersion(ctx context.Context, tx pgx.Tx, v domain.Version) (domain.Release, bool, error)
	InsertRelease(ctx context.Context, tx pgx.Tx, r domain.Release, at time.Time) error
	ActiveRollout(ctx context.Context, tx pgx.Tx, lock bool) (domain.Rollout, bool, error)
	Rollout(ctx context.Context, tx pgx.Tx, id uuid.UUID, lock bool) (domain.Rollout, bool, error)
	InsertRollout(ctx context.Context, tx pgx.Tx, r domain.Rollout, at time.Time) error
	UpdateRollout(ctx context.Context, tx pgx.Tx, r domain.Rollout, at time.Time) error
	AddRolloutDevices(ctx context.Context, tx pgx.Tx, rolloutID uuid.UUID, ids []uuid.UUID) error
	InGroup(ctx context.Context, tx pgx.Tx, rolloutID, deviceID uuid.UUID) (bool, error)
	GroupSize(ctx context.Context, tx pgx.Tx, rolloutID uuid.UUID) (int, error)
	ReportVersion(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, version string, at time.Time) error
	DeviceUpdate(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) (domain.DeviceUpdate, bool, error)
	SaveDeviceUpdate(ctx context.Context, tx pgx.Tx, u domain.DeviceUpdate, at time.Time) error
	CountFinalFailures(ctx context.Context, tx pgx.Tx, rolloutID uuid.UUID, maxAttempts int) (int, error)
	Summary(ctx context.Context, tx pgx.Tx, rolloutID uuid.UUID) (map[domain.UpdateState]int, error)
}

// Store — хранилище образов (исходящий порт; реализация —
// platform/objectstore.Bucket).
type Store interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
}

// Отказы сервера OTA.
var (
	// ErrNoRollout — активного выката нет.
	ErrNoRollout = errors.New("ota: активного выката нет")
	// ErrRolloutActive — уже есть активный выкат: новый — после
	// завершения или отмены текущего.
	ErrRolloutActive = errors.New("ota: уже есть активный выкат")
	// ErrRolloutState — операция не применима к выкату в этом состоянии.
	ErrRolloutState = errors.New("ota: операция не применима к выкату в этом состоянии")
	// ErrUnknownRelease — выпуска такой версии нет.
	ErrUnknownRelease = errors.New("ota: выпуска такой версии нет")
	// ErrUnknownDevice — устройства нет в реестре.
	ErrUnknownDevice = errors.New("ota: устройства нет в реестре")
	// ErrNoOffer — устройству не предлагался этот выпуск в действующем
	// выкате: скачивать и сообщать о нём нечего.
	ErrNoOffer = errors.New("ota: устройству этот выпуск не предлагался")
	// ErrInvalidRollout — доля вне 0–100 либо порог отказов меньше 1.
	ErrInvalidRollout = errors.New("ota: доля выката — 0…100, порог отказов — не меньше 1")
)

// DefaultMaxFailures — порог остановки выката по умолчанию: первый же
// отказ останавливает выкат (R1.0.3, раздел 4.8: на партии пилота отказ
// одного устройства — повод разобраться до остальных).
const DefaultMaxFailures = 1

// ContentType — тип образа в хранилище и в ответе устройству.
const ContentType = "application/octet-stream"

// Service — сервер OTA.
type Service struct {
	pool        *pg.Pool
	repo        Repository
	store       Store
	maxAttempts int
	clock       clock.Clock
	logger      *slog.Logger
}

// New собирает сервер. store — бакет образов; maxAttempts —
// firmware.max_attempts.
func New(pool *pg.Pool, repo Repository, store Store, maxAttempts int, clk clock.Clock, logger *slog.Logger) *Service {
	if maxAttempts < 1 {
		maxAttempts = domain.DefaultMaxAttempts
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{pool: pool, repo: repo, store: store, maxAttempts: maxAttempts, clock: clk, logger: logger}
}

// tx — транзакция под ролью выпуска.
func (s *Service) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	// И-10 tenant-isolation.md: обслуживание устройства без контекста
	// организации — выпуски, выкаты и состояние обновления.
	return s.pool.InSystemTx(ctx, pg.RoleProvisioner, fn)
}

// ObjectKey — ключ образа в бакете: версия и SHA-256 (повторная
// публикация того же файла пишет тот же объект).
func ObjectKey(info domain.ImageInfo) string {
	return "firmware/" + info.Version.String() + "/" + info.SHA256 + ".bin"
}

// Publish проверяет и публикует образ выпуска img (R1.0.3, раздел 4.6.1:
// первая проверка подписи из трёх). Повторная публикация того же файла —
// тот же выпуск (повтор после обрыва); другой файл той же или более ранней
// версии и понижение secure_version — Conflict (ErrDowngrade). Неверный
// образ или подпись — Invalid.
func (s *Service) Publish(ctx context.Context, img []byte, trusted []*rsa.PublicKey) (domain.Release, error) {
	info, err := domain.InspectImage(img, trusted)
	if err != nil {
		return domain.Release{}, apperr.Wrap(apperr.Invalid, err)
	}
	var out domain.Release
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if err := s.repo.LockPublish(ctx, tx); err != nil {
			return err
		}
		existing, ok, err := s.repo.ReleaseByVersion(ctx, tx, info.Version)
		if err != nil {
			return err
		}
		if ok && existing.SHA256 == info.SHA256 {
			out = existing
			return nil
		}
		published, err := s.repo.Releases(ctx, tx)
		if err != nil {
			return err
		}
		if err := domain.CheckDowngrade(info, published); err != nil {
			return apperr.Wrap(apperr.Conflict, err)
		}
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("ota: идентификатор выпуска: %w", err)
		}
		r := domain.Release{ID: id, Version: info.Version, SecureVersion: info.SecureVersion, SHA256: info.SHA256,
			Size: info.Size, ObjectKey: ObjectKey(info), SignerKeyDigest: info.SignerKeyDigest, IDFVersion: info.IDFVersion}
		// Образ — до записи выпуска: выпуск без образа в хранилище
		// устройства получили бы, а скачать не смогли. Объект без выпуска
		// (запись не удалась) безвреден и перезаписывается повтором.
		if err := s.store.Put(ctx, r.ObjectKey, bytes.NewReader(img), int64(len(img)), ContentType); err != nil {
			return apperr.Wrap(apperr.Unavailable, err)
		}
		if err := s.repo.InsertRelease(ctx, tx, r, s.clock.Now()); err != nil {
			return err
		}
		out = r
		return nil
	})
	if err != nil {
		return domain.Release{}, fmt.Errorf("ota: публикация %s: %w", info.Version, err)
	}
	s.logger.InfoContext(ctx, "ota: выпуск опубликован", "version", out.Version.String(),
		"secure_version", out.SecureVersion, "sha256", out.SHA256, "signer", out.SignerKeyDigest)
	return out, nil
}

// Releases — опубликованные выпуски, новые первыми.
func (s *Service) Releases(ctx context.Context) ([]domain.Release, error) {
	var out []domain.Release
	err := s.tx(ctx, func(tx pgx.Tx) (err error) {
		out, err = s.repo.Releases(ctx, tx)
		return err
	})
	return out, err
}

// StartRequest — новый выкат.
type StartRequest struct {
	// Version — версия опубликованного выпуска.
	Version string
	// Devices — явная группа (устройство-образец, группа OTA партии).
	Devices []uuid.UUID
	// Percent — доля парка 0–100.
	Percent int
	// MaxFailures — порог остановки; 0 — DefaultMaxFailures.
	MaxFailures int
}

// StartRollout начинает выкат выпуска; активный выкат уже есть — Conflict.
func (s *Service) StartRollout(ctx context.Context, req StartRequest) (domain.Rollout, error) {
	if req.MaxFailures == 0 {
		req.MaxFailures = DefaultMaxFailures
	}
	if req.Percent < 0 || req.Percent > 100 || req.MaxFailures < 1 {
		return domain.Rollout{}, apperr.Wrap(apperr.Invalid, ErrInvalidRollout)
	}
	v, err := domain.ParseVersion(req.Version)
	if err != nil {
		return domain.Rollout{}, apperr.Wrap(apperr.Invalid, err)
	}
	var out domain.Rollout
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, ok, err := s.repo.ActiveRollout(ctx, tx, true); err != nil || ok {
			if err == nil {
				err = apperr.Wrap(apperr.Conflict, ErrRolloutActive)
			}
			return err
		}
		release, ok, err := s.repo.ReleaseByVersion(ctx, tx, v)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.Wrap(apperr.NotFound, ErrUnknownRelease)
		}
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("ota: идентификатор выката: %w", err)
		}
		out = domain.Rollout{ID: id, ReleaseID: release.ID, State: domain.RolloutRunning, Percent: req.Percent,
			MaxFailures: req.MaxFailures}
		if err := s.repo.InsertRollout(ctx, tx, out, s.clock.Now()); err != nil {
			return err
		}
		if err := s.repo.AddRolloutDevices(ctx, tx, id, req.Devices); err != nil {
			if errors.Is(err, ErrUnknownDevice) {
				return apperr.Wrap(apperr.NotFound, err)
			}
			return err
		}
		return nil
	})
	if err != nil {
		return domain.Rollout{}, fmt.Errorf("ota: начало выката: %w", err)
	}
	s.logger.InfoContext(ctx, "ota: выкат начат", "rollout_id", out.ID, "version", v.String(),
		"devices", len(req.Devices), "percent", out.Percent, "max_failures", out.MaxFailures)
	return out, nil
}

// Change — изменение активного выката.
type Change struct {
	// Percent — новая доля; nil — без изменения.
	Percent *int
	// AddDevices — пополнение явной группы.
	AddDevices []uuid.UUID
	// MaxFailures — новый порог; nil — без изменения.
	MaxFailures *int
	// State — Running (возобновить), Paused (остановить), Completed,
	// Cancelled; пусто — без изменения.
	State domain.RolloutState
}

// ChangeRollout меняет активный выкат. Возобновление выката,
// остановленного порогом отказов, — решение ответственного за выпуск
// (обычно вместе с повышением порога или после разбора отказов).
func (s *Service) ChangeRollout(ctx context.Context, c Change) (domain.Rollout, error) {
	if (c.Percent != nil && (*c.Percent < 0 || *c.Percent > 100)) || (c.MaxFailures != nil && *c.MaxFailures < 1) {
		return domain.Rollout{}, apperr.Wrap(apperr.Invalid, ErrInvalidRollout)
	}
	var out domain.Rollout
	err := s.tx(ctx, func(tx pgx.Tx) error {
		r, ok, err := s.repo.ActiveRollout(ctx, tx, true)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.Wrap(apperr.NotFound, ErrNoRollout)
		}
		if c.Percent != nil {
			r.Percent = *c.Percent
		}
		if c.MaxFailures != nil {
			r.MaxFailures = *c.MaxFailures
		}
		switch c.State {
		case "":
		case domain.RolloutRunning:
			r.State, r.PauseReason = domain.RolloutRunning, ""
		case domain.RolloutPaused:
			r.State, r.PauseReason = domain.RolloutPaused, domain.PauseManual
		case domain.RolloutCompleted, domain.RolloutCancelled:
			r.State, r.PauseReason = c.State, ""
		default:
			return apperr.Wrap(apperr.Invalid, ErrRolloutState)
		}
		if err := s.repo.UpdateRollout(ctx, tx, r, s.clock.Now()); err != nil {
			return err
		}
		if err := s.repo.AddRolloutDevices(ctx, tx, r.ID, c.AddDevices); err != nil {
			if errors.Is(err, ErrUnknownDevice) {
				return apperr.Wrap(apperr.NotFound, err)
			}
			return err
		}
		out = r
		return nil
	})
	if err != nil {
		return domain.Rollout{}, fmt.Errorf("ota: изменение выката: %w", err)
	}
	s.logger.InfoContext(ctx, "ota: выкат изменён", "rollout_id", out.ID, "state", out.State,
		"percent", out.Percent, "max_failures", out.MaxFailures, "added_devices", len(c.AddDevices))
	return out, nil
}

// Status — сводка активного выката.
type Status struct {
	Rollout   domain.Rollout
	Release   domain.Release
	GroupSize int
	// Devices — число устройств выката по состояниям обновления.
	Devices map[domain.UpdateState]int
	// Failures — отказы, учитываемые в порог остановки.
	Failures int
}

// RolloutStatus — сводка активного выката; нет выката — NotFound.
func (s *Service) RolloutStatus(ctx context.Context) (Status, error) {
	var st Status
	err := s.tx(ctx, func(tx pgx.Tx) error {
		r, ok, err := s.repo.ActiveRollout(ctx, tx, false)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.Wrap(apperr.NotFound, ErrNoRollout)
		}
		st.Rollout = r
		if st.Release, _, err = s.repo.Release(ctx, tx, r.ReleaseID); err != nil {
			return err
		}
		if st.GroupSize, err = s.repo.GroupSize(ctx, tx, r.ID); err != nil {
			return err
		}
		if st.Devices, err = s.repo.Summary(ctx, tx, r.ID); err != nil {
			return err
		}
		st.Failures, err = s.repo.CountFinalFailures(ctx, tx, r.ID, s.maxAttempts)
		return err
	})
	return st, err
}

// Offer — предложение обновления устройству (FirmwareUpdate контракта).
type Offer struct {
	ReleaseID     uuid.UUID
	Version       string
	SecureVersion int
	Size          int
	SHA256        string
}

// Check — проверка обновления устройством deviceID с версией current
// (checkFirmwareUpdate). false — обновления нет. Версия записывается
// всегда: по ней ответственный за выпуск видит, на чём работает парк.
// Версия не вида MAJOR.MINOR.PATCH (сборка разработчика, симулятор) —
// обновления нет: понижение или переход на неизвестно что хуже отсутствия
// обновления.
func (s *Service) Check(ctx context.Context, deviceID uuid.UUID, current string) (Offer, bool, error) {
	var (
		offer   Offer
		offered bool
	)
	err := s.tx(ctx, func(tx pgx.Tx) error {
		now := s.clock.Now()
		if err := s.repo.ReportVersion(ctx, tx, deviceID, current, now); err != nil {
			return err
		}
		cur, ok := parseCurrent(current)
		if !ok {
			return nil
		}
		r, active, err := s.repo.ActiveRollout(ctx, tx, false)
		if err != nil || !active || r.State != domain.RolloutRunning {
			return err
		}
		inGroup, err := s.repo.InGroup(ctx, tx, r.ID, deviceID)
		if err != nil || !r.Eligible(deviceID, inGroup) {
			return err
		}
		release, ok, err := s.repo.Release(ctx, tx, r.ReleaseID)
		if err != nil || !ok {
			return err
		}
		prev, _, err := s.repo.DeviceUpdate(ctx, tx, deviceID)
		if err != nil {
			return err
		}
		next := domain.DeviceUpdate{DeviceID: deviceID, RolloutID: r.ID}
		switch domain.DecideOffer(release, cur, prev, r.ID, s.maxAttempts) {
		case domain.OfferNone:
			return nil
		case domain.OfferRepeat:
			offered = true
		case domain.OfferNew:
			next.State, next.Attempts = domain.UpdateOffered, 1
			if prev.RolloutID == r.ID {
				next.Attempts = prev.Attempts + 1
			}
			if err := s.repo.SaveDeviceUpdate(ctx, tx, next, now); err != nil {
				return err
			}
			offered = true
		case domain.OfferDone:
			next.State, next.Attempts = domain.UpdateSucceeded, prev.Attempts
			if prev.RolloutID != r.ID {
				next.Attempts = 0
			}
			return s.repo.SaveDeviceUpdate(ctx, tx, next, now)
		}
		offer = Offer{ReleaseID: release.ID, Version: release.Version.String(), SecureVersion: release.SecureVersion,
			Size: release.Size, SHA256: release.SHA256}
		return nil
	})
	if err != nil {
		return Offer{}, false, fmt.Errorf("ota: проверка обновления: %w", err)
	}
	return offer, offered, nil
}

// parseCurrent — версия устройства; false — не вида MAJOR.MINOR.PATCH.
func parseCurrent(s string) (domain.Version, bool) {
	v, err := domain.ParseVersion(s)
	return v, err == nil
}

// Image открывает образ выпуска releaseID для устройства deviceID
// (downloadFirmwareImage): только выпуск, предложенный этому устройству в
// действующем выкате, — иначе NotFound. Поток закрывает вызывающий.
func (s *Service) Image(ctx context.Context, deviceID, releaseID uuid.UUID) (io.ReadCloser, domain.Release, error) {
	var release domain.Release
	err := s.tx(ctx, func(tx pgx.Tx) error {
		u, ok, err := s.repo.DeviceUpdate(ctx, tx, deviceID)
		if err != nil {
			return err
		}
		if !ok || u.State != domain.UpdateOffered {
			return apperr.Wrap(apperr.NotFound, ErrNoOffer)
		}
		r, ok, err := s.repo.Rollout(ctx, tx, u.RolloutID, false)
		if err != nil {
			return err
		}
		if !ok || r.State != domain.RolloutRunning || r.ReleaseID != releaseID {
			return apperr.Wrap(apperr.NotFound, ErrNoOffer)
		}
		release, ok, err = s.repo.Release(ctx, tx, releaseID)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.Wrap(apperr.NotFound, ErrNoOffer)
		}
		return nil
	})
	if err != nil {
		return nil, domain.Release{}, fmt.Errorf("ota: образ для устройства: %w", err)
	}
	body, _, err := s.store.Get(ctx, release.ObjectKey)
	if err != nil {
		return nil, domain.Release{}, apperr.Wrap(apperr.Unavailable, fmt.Errorf("ota: образ %s: %w", release.Version, err))
	}
	return body, release, nil
}

// Report — результат обновления от устройства (reportFirmwareUpdate):
// выпуск releaseID должен быть предложен устройству (иначе NotFound).
// Повтор того же отчёта ничего не меняет. Отказ, учитываемый в порог
// (откат образа, исчерпанные попытки), может остановить выкат — тогда
// остальным устройствам образ больше не предлагается.
func (s *Service) Report(ctx context.Context, deviceID, releaseID uuid.UUID, outcome domain.Outcome, reason string) error {
	var paused domain.Rollout
	err := s.tx(ctx, func(tx pgx.Tx) error {
		u, ok, err := s.repo.DeviceUpdate(ctx, tx, deviceID)
		if err != nil {
			return err
		}
		if !ok || u.RolloutID == uuid.Nil {
			return apperr.Wrap(apperr.NotFound, ErrNoOffer)
		}
		r, ok, err := s.repo.Rollout(ctx, tx, u.RolloutID, true)
		if err != nil {
			return err
		}
		if !ok || r.ReleaseID != releaseID {
			return apperr.Wrap(apperr.NotFound, ErrNoOffer)
		}
		next := u
		switch outcome {
		case domain.OutcomeSucceeded:
			next.State, next.LastError = domain.UpdateSucceeded, ""
		case domain.OutcomeFailed:
			next.State, next.LastError = domain.UpdateFailed, reason
		case domain.OutcomeRolledBack:
			next.State, next.LastError = domain.UpdateRolledBack, reason
		default:
			return apperr.Wrap(apperr.Invalid, fmt.Errorf("ota: неизвестный результат %q", outcome))
		}
		if next == u {
			return nil
		}
		// Успех не отменяется поздним отчётом об отказе прежней попытки.
		if u.State == domain.UpdateSucceeded {
			return nil
		}
		if err := s.repo.SaveDeviceUpdate(ctx, tx, next, s.clock.Now()); err != nil {
			return err
		}
		if !domain.FinalFailure(next, s.maxAttempts) || r.State != domain.RolloutRunning {
			return nil
		}
		failures, err := s.repo.CountFinalFailures(ctx, tx, r.ID, s.maxAttempts)
		if err != nil || failures < r.MaxFailures {
			return err
		}
		r.State, r.PauseReason = domain.RolloutPaused, domain.PauseFailureThreshold
		if err := s.repo.UpdateRollout(ctx, tx, r, s.clock.Now()); err != nil {
			return err
		}
		paused = r
		return nil
	})
	if err != nil {
		return fmt.Errorf("ota: отчёт устройства: %w", err)
	}
	s.logger.InfoContext(ctx, "ota: отчёт устройства", "device_id", deviceID, "release_id", releaseID,
		"outcome", string(outcome), "reason", reason)
	if paused.ID != uuid.Nil {
		s.logger.WarnContext(ctx, "ota: выкат остановлен по порогу отказов", "rollout_id", paused.ID,
			"max_failures", paused.MaxFailures)
	}
	return nil
}
