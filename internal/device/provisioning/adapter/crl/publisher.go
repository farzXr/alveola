// Package crl — точка публикации списка отзыва сертификатов устройств
// (C4 L4 10f/05-crl-publisher.puml, CRL Publisher; R1.1.5; FR-17b,
// NFR-SEC-5).
//
// Брокер проверяет сертификат устройства по списку отзыва при каждом
// подключении (listeners.ssl.default.ssl_options.enable_crl_check) и
// забирает список САМ (brokerPullsRule) по адресу из расширения
// crlDistributionPoints сертификата. Адрес — служебный слушатель serve
// (GET /pki/device.crl), а не step-ca: на EMQX 5.8.6 проверено, что без
// списка брокер отказывает ВСЕМ подключениям сертификатов с этим адресом,
// а у центра одна реплика — его перезапуск остановил бы подключения
// парка. Приложение работает в двух репликах и отдаёт последний
// полученный список, даже когда центр недоступен (до nextUpdate, 24 ч).
//
// Откуда берётся список:
//
//   - Refresh — по требованию: после каждого отзыва (pki.Revoker, шаг 2
//     последовательности отзыва): получить у центра, сохранить в
//     devices.device_crl и сразу отдавать;
//   - Run — периодически (DefaultInterval): так вторая реплика узнаёт об
//     отзыве, выполненном первой, не позже чем через интервал, а список,
//     перевыпущенный центром по расписанию (renewPeriod), доходит до
//     брокера раньше истечения прежнего;
//   - при недоступности центра — из devices.device_crl: перезапущенная
//     реплика отдаёт список, полученный другой.
//
// OCSP нет и не будет (noOcspRule): ни центр, ни брокер его для
// клиентских сертификатов не поддерживают.
package crl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"alveola/internal/device/provisioning/domain"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/pg"
)

// Path — адрес списка на служебном слушателе serve. Полный адрес
// (http://<сервис приложения>:9090/pki/device.crl) записан в шаблон
// сертификата устройства (deploy/step-ca/device.tpl, crlDistributionPoints)
// и в его IssuingDistributionPoint (ca.json, crl.idpURL).
const Path = "/pki/device.crl"

// DefaultInterval — период получения списка у центра. Вместе с периодом
// обновления кэша брокера (EMQX 5.8.9: не чаще раза в минуту, см.
// deploy/emqx/emqx.conf) он ограничивает время, за которое отзыв доходит
// до брокера без запрета идентификатора клиента: 60 + 10 с. Окно
// закрывает запрет (pki.Revoker), его срок больше этой суммы.
const DefaultInterval = 10 * time.Second

// AgeMetric — возраст отдаваемого списка: секунды с момента, когда он
// получен от центра (10f/05, freshnessRule; оповещение AL-CRL-STALE).
const AgeMetric = "alveola_device_crl_age_seconds"

// Source — удостоверяющий центр, выпускающий список (stepca.Client).
type Source interface {
	CRL(ctx context.Context) ([]byte, error)
}

// Store — сохранённый список (repo.CRLs, devices.device_crl).
type Store interface {
	Put(ctx context.Context, tx pgx.Tx, c domain.CRL) error
	Get(ctx context.Context, tx pgx.Tx) (domain.CRL, error)
}

// Publisher — точка публикации списка отзыва.
type Publisher struct {
	pool     *pg.Pool
	source   Source
	store    Store
	clock    clock.Clock
	interval time.Duration
	logger   *slog.Logger

	mu      sync.RWMutex
	current *domain.CRL
}

// NewPublisher — публикатор с периодом interval (0 — DefaultInterval);
// регистрирует метрику возраста списка.
func NewPublisher(pool *pg.Pool, source Source, store Store, clk clock.Clock, interval time.Duration,
	mp metric.MeterProvider, logger *slog.Logger) (*Publisher, error) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	if logger == nil {
		logger = slog.Default()
	}
	if mp == nil {
		mp = otelapi.GetMeterProvider()
	}
	p := &Publisher{pool: pool, source: source, store: store, clock: clk, interval: interval, logger: logger}
	meter := mp.Meter("alveola/internal/device/provisioning")
	age, err := meter.Float64ObservableGauge(AgeMetric, metric.WithUnit("s"),
		metric.WithDescription("Возраст списка отзыва устройств, который отдаёт точка публикации: секунды с получения от центра"))
	if err != nil {
		return nil, err
	}
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		if c := p.Current(); c != nil {
			o.ObserveFloat64(age, p.clock.Now().Sub(c.FetchedAt).Seconds())
		}
		return nil
	}, age)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Refresh получает список у центра, сохраняет его и сразу отдаёт
// (10f/05, PublishAndRefresh). Ошибка — список не обновлён: отзыв
// повторяется (pki.Revoker).
func (p *Publisher) Refresh(ctx context.Context) error {
	der, err := p.source.CRL(ctx)
	if err != nil {
		return fmt.Errorf("crl: получение у центра: %w", err)
	}
	c, err := domain.ParseCRL(der, p.clock.Now())
	if err != nil {
		return fmt.Errorf("crl: %w", err)
	}
	// И-10 tenant-isolation.md: список общий для всех устройств, без
	// контекста организации.
	if err := p.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		return p.store.Put(ctx, tx, c)
	}); err != nil {
		return err
	}
	p.set(c)
	return nil
}

// Reload читает список, сохранённый в базе (другой репликой), и отдаёт
// его, если он не старше текущего.
func (p *Publisher) Reload(ctx context.Context) error {
	var c domain.CRL
	err := p.pool.InSystemTx(ctx, pg.RoleProvisioner, func(tx pgx.Tx) error {
		var err error
		c, err = p.store.Get(ctx, tx)
		return err
	})
	if err != nil {
		return err
	}
	p.set(c)
	return nil
}

// Run обновляет список раз в интервал до отмены ctx. Отказ центра — не
// отказ процесса: отдаётся последний список (из памяти либо из базы), а
// возраст списка растёт и виден метрикой.
func (p *Publisher) Run(ctx context.Context) error {
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		p.tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (p *Publisher) tick(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, p.interval)
	defer cancel()
	err := p.Refresh(ctx)
	if err == nil || ctx.Err() != nil {
		return
	}
	p.logger.WarnContext(ctx, "список отзыва устройств: центр недоступен, отдаётся сохранённый", "err", err)
	if err := p.Reload(ctx); err != nil && ctx.Err() == nil {
		p.logger.WarnContext(ctx, "список отзыва устройств: сохранённого списка нет", "err", err)
	}
}

// set заменяет текущий список более новым либо тем же, полученным позже;
// более старый (ответ, обогнанный другим) отбрасывается.
func (p *Publisher) set(c domain.CRL) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current != nil {
		if p.current.NewerThan(c) {
			return
		}
		if !c.NewerThan(*p.current) && !c.FetchedAt.After(p.current.FetchedAt) {
			return
		}
	}
	p.current = &c
}

// Current — отдаваемый список; nil — ещё не получен.
func (p *Publisher) Current() *domain.CRL {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.current
}

// ServeHTTP — GET /pki/device.crl: список в DER (RFC 5280, раздел 4.2.1.13:
// по адресу распределения — DER, тип application/pkix-crl). Списка нет ни
// в памяти, ни в базе — 503: брокер тогда отказывает подключениям, и это
// видно по метрике и журналу, а не маскируется пустым списком.
func (p *Publisher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := p.Current()
	if c == nil {
		if err := p.Reload(r.Context()); err != nil {
			level := slog.LevelError
			if errors.Is(err, context.Canceled) {
				level = slog.LevelWarn
			}
			p.logger.Log(r.Context(), level, "список отзыва устройств запрошен брокером, но не получен", "err", err)
			http.Error(w, "список отзыва ещё не получен", http.StatusServiceUnavailable)
			return
		}
		c = p.Current()
	}
	w.Header().Set("Content-Type", "application/pkix-crl")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(c.DER) //nolint:errcheck // ответ брокеру; обрыв — его повтор
}
