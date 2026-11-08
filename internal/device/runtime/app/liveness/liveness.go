// Package liveness — состояние связи устройств по признаку живости
// (C4 L4 10h/02-liveness-tracker.puml, 10h/04-timeout-sweeper.puml;
// FR-16, FR-18a, NFR-PERF-3; US-310).
//
// Признак живости — отдельное сообщение devices/{id}/heartbeat с периодом
// 30 с, не зависящим от интервала передачи показаний (FR-18a): при
// интервале 300 с показания приходят реже порога, а состояние связи от
// них не зависит. Каждый признак продлевает срок устройства (сейчас плюс
// 85 с) в индексе обхода; обход раз в 5 с переводит в «нет связи»
// устройства с истёкшим сроком — одной атомарной операцией хранилища, и
// событие device.status.changed публикуется только по возвращённому ею
// признаку фактической смены (10h/03, claimExpiredScript).
//
// «Пустое хранилище не означает, что все устройства молчат» (10h/03,
// coldStartRule): обход не знает устройств без записи и ничего о них не
// публикует. Чтобы устройство, замолчавшее во время утраты хранилища,
// не осталось необнаруженным навсегда, индекс засевается из реестра
// привязанных устройств — при запуске и при утрате хранилища — со сроком
// «сейчас плюс порог» (seedRule, строка И-8 реестра служебных доступов):
// живые устройства за этот льготный период отмечаются, молчащие — нет.
package liveness

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/runtime/domain"
)

// Store — хранилище состояний и индекс обхода (исходящий порт;
// реализация — internal/device/runtime/adapter/cache.RedisStatusStore;
// C4 L4 10h/03, StatusStore). Методы, меняющие состояние, сами решают,
// произошла ли смена, и возвращают её: вычислять признак смены
// вызывающему означало бы вернуть окно гонки.
type Store interface {
	// Heartbeat — признак живости устройства id в момент at: состояние
	// ONLINE, срок — at + timeout. tracked = false — записи нет
	// (устройство не привязано): признак не учитывается. changed —
	// переход в ONLINE из другого состояния.
	Heartbeat(ctx context.Context, id uuid.UUID, at time.Time, timeout time.Duration) (t domain.Transition, changed, tracked bool, err error)
	// ClaimExpired — отбор устройств шарда со сроком не позже now (не
	// больше batch), перевод в OFFLINE и удаление из индекса — одной
	// атомарной операцией; возвращает только фактические переходы.
	// fence — ограждающий номер координатора (10h/05): номер меньше
	// виденного по шарду — ErrStaleFence без отбора; 0 — без проверки.
	ClaimExpired(ctx context.Context, shard int, now time.Time, batch int, fence int64) ([]domain.Transition, error)
	// CleanDisconnect — штатное отключение устройства id в момент at
	// (вебхук присутствия брокера, R1.2.5): OFFLINE с причиной
	// CLEAN_DISCONNECT и срок возврата at + window в индексе. tracked =
	// false — записи нет; changed = false — устройство уже не на связи или
	// событие опоздало (признак живости или подключение моложе него).
	CleanDisconnect(ctx context.Context, id uuid.UUID, at time.Time, window time.Duration) (t domain.Transition, changed, tracked bool, err error)
	// CertificateRevoked — сертификат привязанного устройства отозван без
	// отвязки (R1.6.2): OFFLINE с причиной CERTIFICATE_REVOKED, запись
	// снимается с обхода, но остаётся. Возвращает переход для события:
	// записи нет (хранилище утрачено) — переход из UNKNOWN с организацией
	// ref; publish = false — запись другой организации (устройство с тех
	// пор перепривязано), событие не нужно.
	CertificateRevoked(ctx context.Context, ref domain.DeviceRef, at time.Time) (t domain.Transition, publish bool, err error)
	// Requeue возвращает переход t, событие о котором опубликовать не
	// удалось: прежнее состояние и запись в индексе — следующий обход
	// отберёт устройство снова.
	Requeue(ctx context.Context, t domain.Transition) error
	// Track — устройство привязано к организации (или сменило площадку):
	// запись с организацией и площадкой; смена организации сбрасывает
	// состояние в UNKNOWN. В индекс обхода запись не попадает до первого
	// признака живости.
	Track(ctx context.Context, ref domain.DeviceRef) error
	// Remove снимает устройство с наблюдения и возвращает прежнюю запись
	// (found = false — её не было).
	Remove(ctx context.Context, id uuid.UUID) (prev domain.Liveness, found bool, err error)
	// Seed засевает привязанные устройства: устройству без записи —
	// запись UNKNOWN и срок deadline в индексе; у существующей записи
	// уточняются организация и площадка, состояние не меняется.
	// Возвращает число новых записей.
	Seed(ctx context.Context, refs []domain.DeviceRef, deadline time.Time) (int, error)
	// Seeded сообщает, засеяно ли хранилище; MarkSeeded отмечает засев.
	// Отметка исчезает вместе с данными хранилища — по её отсутствию
	// обход узнаёт об утрате и засевает индекс заново.
	Seeded(ctx context.Context) (bool, error)
	MarkSeeded(ctx context.Context) error
	// Get — запись состояния; found = false — её нет.
	Get(ctx context.Context, id uuid.UUID) (l domain.Liveness, found bool, err error)
}

// Producer — публикация device.status.changed (исходящий порт;
// реализация — internal/device/runtime/adapter/bus.StatusChangeProducer;
// 10h/06).
type Producer interface {
	Publish(ctx context.Context, t domain.Transition) error
}

// BoundLister — привязанные устройства всех организаций для засева
// (исходящий порт; реализация — internal/device/runtime/adapter/repo;
// 10f/13, BoundDeviceLister; строка И-8 реестра).
type BoundLister interface {
	// ListBound читает привязанные устройства в транзакции под ролью
	// alveola_liveness_seeder.
	ListBound(ctx context.Context, tx pgx.Tx) ([]domain.DeviceRef, error)
}
