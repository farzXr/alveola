package pg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"alveola/internal/platform/config"
)

// ErrMissingTenantContext — InTenantTx вызван без организации. Пустой
// tenant_id дал бы политику, не пропускающую ни одной строки, а
// молчаливая пустая выборка хуже отказа: её принимают за «данных нет».
var ErrMissingTenantContext = errors.New("pg: не задан контекст организации")

// ErrUnknownSystemRole — роль не из реестра служебных доступов.
var ErrUnknownSystemRole = errors.New("pg: роль не из реестра служебных доступов")

// connectTimeout ограничивает проверку соединения при старте: процесс,
// не достучавшийся до базы, завершается с понятной ошибкой, а не висит.
const connectTimeout = 10 * time.Second

// dialTimeout ограничивает установку каждого нового соединения пула
// (TCP, TLS, аутентификация), если в pg.dsn нет connect_timeout. Без него
// подключение к адресу экземпляра на отказавшем узле ждёт исчерпания
// повторов SYN ядром — около двух минут, — занимая место в пуле: пул
// создаёт соединение в фоне и после отмены контекста запроса. Учение
// отказа узла (R2.1.2): приложение возвращалось через 2 минуты после
// остановки узла, при новом главном экземпляре уже через 70–90 с.
const dialTimeout = 5 * time.Second

// Pool — пул соединений пользователя приложения alveola.
type Pool struct {
	pool *pgxpool.Pool
}

// New открывает пул по конфигурации и проверяет соединение.
// Возвращаемая функция закрывает пул; её вызывает cleanup
// Wire-инжектора.
func New(ctx context.Context, cfg config.PG) (*Pool, func(), error) {
	pcfg, err := pgxpool.ParseConfig(cfg.DSN.Reveal())
	if err != nil {
		// Текст ошибки разбора может содержать DSN целиком.
		return nil, nil, errors.New("pg.dsn: строка подключения не разбирается")
	}
	pcfg.MaxConns = cfg.MaxConns
	if pcfg.ConnConfig.ConnectTimeout == 0 {
		pcfg.ConnConfig.ConnectTimeout = dialTimeout
	}
	// Спаны запросов (13a, раздел 7: otelpgx). Значения параметров в
	// атрибуты не попадают — только текст запроса.
	pcfg.ConnConfig.Tracer = otelpgx.NewTracer()

	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		return nil, nil, fmt.Errorf("pg: пул соединений: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, nil, fmt.Errorf("pg: нет соединения с базой: %w", err)
	}
	return &Pool{pool: pool}, pool.Close, nil
}

// Ping проверяет соединение (зонд готовности /readyz).
//
// Отказ не ошибкой сервера (таймаут, обрыв) сбрасывает пул: при отказе
// узла главного экземпляра соединения к нему не рвутся — пакеты уходят в
// пустоту, и каждое простаивающее соединение отдаёт зависание первому, кто
// его возьмёт. Без сброса зонд закрывал по одному такому соединению за
// попытку, и под возвращался в балансировку через десятки секунд после
// переключения на реплику (учение отказа узла, R2.1.2). Ошибка сервера
// (PgError) — база отвечает, соединения живы, сброс не нужен.
func (p *Pool) Ping(ctx context.Context) error {
	err := p.pool.Ping(ctx)
	var pgErr *pgconn.PgError
	if err != nil && !errors.As(err, &pgErr) {
		p.pool.Reset()
	}
	return err
}

// InTenantTx выполняет fn в транзакции с установленным контекстом
// организации. Единственный разрешённый способ обращения к таблицам,
// защищённым RLS (tenant-isolation.md, раздел 2).
//
// Контекст устанавливается set_config(..., true) — эквивалентом SET
// LOCAL, действующим до конца транзакции. Не SET LOCAL: команда SET не
// принимает связанных параметров, а склейка значения в текст запроса —
// внедрение SQL в команду, управляющую изоляцией. Не SET и не
// set_config(..., false): настройка пережила бы транзакцию и досталась
// бы следующему запросу из пула — запросу другой организации.
func (p *Pool) InTenantTx(ctx context.Context, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	if tenantID == uuid.Nil {
		return ErrMissingTenantContext
	}
	return p.inTx(ctx, func(tx pgx.Tx) error {
		if err := setTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		return fn(tx)
	})
}

// InSystemTx выполняет fn в транзакции БЕЗ контекста организации под
// служебной ролью role (tenant-isolation.md, раздел 2.1). Роль
// переключается SET LOCAL ROLE и возвращается к alveola по завершении
// транзакции. Роль не из реестра — ErrUnknownSystemRole.
//
// Каждый вызов обязан иметь комментарий со ссылкой на строку реестра:
//
//	// И-6 tenant-isolation.md: перебор организаций заданием SuspendExpired.
//	err := pool.InSystemTx(ctx, pg.RoleTenantScanner, func(tx pgx.Tx) error { ... })
func (p *Pool) InSystemTx(ctx context.Context, role SystemRole, fn func(pgx.Tx) error) error {
	if !role.valid() {
		return fmt.Errorf("%w: %q", ErrUnknownSystemRole, string(role))
	}
	return p.inTx(ctx, func(tx pgx.Tx) error {
		if err := setRole(ctx, tx, role); err != nil {
			return err
		}
		return fn(tx)
	})
}

// InSystemTenantTx — InSystemTx с установленным контекстом организации.
// Нужен строкам реестра, у которых политика служебной роли проверяет
// контекст: привязка устройства (И-1) видит только непривязанные
// устройства (USING (tenant_id IS NULL)) и присваивает им только текущую
// организацию (WITH CHECK (tenant_id = <контекст>)).
func (p *Pool) InSystemTenantTx(ctx context.Context, role SystemRole, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	if !role.valid() {
		return fmt.Errorf("%w: %q", ErrUnknownSystemRole, string(role))
	}
	if tenantID == uuid.Nil {
		return ErrMissingTenantContext
	}
	return p.inTx(ctx, func(tx pgx.Tx) error {
		if err := setTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		if err := setRole(ctx, tx, role); err != nil {
			return err
		}
		return fn(tx)
	})
}

// LeaveSystemRole возвращает транзакцию InSystemTx или InSystemTenantTx
// к пользователю приложения до её конца (SET LOCAL ROLE NONE): служебная
// часть единицы работы выполнена, дальше действуют права и политики
// рабочей роли — для InSystemTenantTx с контекстом её организации.
//
// Нужен там, где служебная операция и запись события в исходящую таблицу
// модуля обязаны быть одной транзакцией (transactional-outbox.puml), а
// прав на исходящую таблицу у служебной роли нет и быть не должно
// (tenant-isolation.md, раздел 5, правило 2): привязка устройства (И-1) и
// отвязка (И-2) пишут событие тем же путём, что InTenantTx, — под
// политикой tenant_isolation с WITH CHECK по контексту (R0.5.2).
func LeaveSystemRole(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE NONE"); err != nil {
		return fmt.Errorf("pg: возврат к рабочей роли: %w", err)
	}
	return nil
}

// EnterSystemRole переключает транзакцию InSystemTx или InSystemTenantTx
// на другую служебную роль реестра до её конца (SET LOCAL ROLE) — там,
// где одна единица работы последовательно выполняет операции двух строк
// реестра: принудительная перепривязка (R1.4.5) проверяет предел
// устройств целевой организации ролью привязки (И-1) и меняет организацию
// устройства функцией роли поддержки (И-2) — в одной транзакции, иначе
// предел проверялся бы без консультативной блокировки на время изменения.
func EnterSystemRole(ctx context.Context, tx pgx.Tx, role SystemRole) error {
	if !role.valid() {
		return fmt.Errorf("pg: %q не служебная роль реестра", role)
	}
	return setRole(ctx, tx, role)
}

// InPlatformTx выполняет fn в транзакции рабочей роли БЕЗ контекста
// организации и без служебной роли — для служебных таблиц платформы, в
// которых нет tenant_id и данных организации: журнал доставок шины
// (platform.bus_deliveries) и очередь заданий river. Таблицы под RLS в
// такой транзакции видны пустыми (политика с NULLIF не пропускает ни
// одной строки), поэтому обращение к данным организации через неё
// невозможно и не маскируется под успех.
func (p *Pool) InPlatformTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return p.inTx(ctx, fn)
}

// WithAdvisoryLock выполняет fn в транзакции, удерживая консультативную
// блокировку key до её конца (решение Р-11: Scheduler, проверка квоты
// правил). Ожидание блокировки прерывается отменой ctx. Контекст
// организации не устанавливается: таблицы под RLS внутри fn не видны.
// Для блокировки внутри InTenantTx — AdvisoryXactLock.
func (p *Pool) WithAdvisoryLock(ctx context.Context, key int64, fn func(pgx.Tx) error) error {
	return p.inTx(ctx, func(tx pgx.Tx) error {
		if err := AdvisoryXactLock(ctx, tx, key); err != nil {
			return err
		}
		return fn(tx)
	})
}

// AdvisoryXactLock берёт консультативную блокировку key до конца
// транзакции tx (pg_advisory_xact_lock): например, проверка квоты правил
// внутри InTenantTx.
func AdvisoryXactLock(ctx context.Context, tx pgx.Tx, key int64) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, key); err != nil {
		return fmt.Errorf("pg: консультативная блокировка %d: %w", key, err)
	}
	return nil
}

// inTx открывает транзакцию, выполняет fn и фиксирует её. Если fn
// вернула ошибку, запаниковала или завершила горутину (t.FailNow в
// тесте — runtime.Goexit), транзакция откатывается, и соединение
// возвращается в пул: незавершённая транзакция удерживала бы соединение
// навсегда.
func (p *Pool) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return inTx(ctx, p.pool, fn)
}

func inTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) (err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pg: начало транзакции: %w", err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		// WithoutCancel: откат должен дойти до базы и тогда, когда
		// ошибкой fn стала отмена ctx.
		if rbErr := tx.Rollback(context.WithoutCancel(ctx)); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			err = errors.Join(err, fmt.Errorf("pg: откат: %w", rbErr))
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pg: фиксация транзакции: %w", err)
	}
	committed = true
	return nil
}

func setTenant(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	// is_local = true → действует до конца транзакции.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID.String()); err != nil {
		return fmt.Errorf("pg: контекст организации: %w", err)
	}
	return nil
}

func setRole(ctx context.Context, tx pgx.Tx, role SystemRole) error {
	return setLocalRole(ctx, tx, string(role))
}

func setLocalRole(ctx context.Context, tx pgx.Tx, role string) error {
	// SET не принимает параметров; имя роли — из закрытого перечня и
	// экранируется как идентификатор, поэтому склейка безопасна.
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		return fmt.Errorf("pg: служебная роль %s: %w", role, err)
	}
	return nil
}
