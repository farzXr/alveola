package cleanup

import (
	"context"
	"fmt"

	"alveola/internal/scheduler/domain"
)

// ActivityPurger — удаление записей журнала действий организаций с
// истёкшим сроком хранения (adapter/repo.ActivityPurger, строка И-15
// реестра служебных доступов).
type ActivityPurger interface {
	// DeleteExpired удаляет не больше limit записей с истёкшим сроком
	// хранения (expires_at не позже текущего момента базы) и возвращает
	// число удалённых.
	DeleteExpired(ctx context.Context, limit int) (int64, error)
}

// Activity — задание очистки журнала действий организаций (FR-35a,
// R2.7.1; 06-data-contracts.md, раздел 4.2: ACTIVITY_LOG хранится «по
// сроку тарифа»). Срок каждой записи вычислен при записи и пересчитан
// при смене тарифа (колонка expires_at), поэтому задание не обходит
// организации и не спрашивает их тариф.
type Activity struct {
	purger ActivityPurger
}

// NewActivity — очистка журнала над purger.
func NewActivity(purger ActivityPurger) *Activity { return &Activity{purger: purger} }

// Run удаляет записи с истёкшим сроком пакетами BatchSize до исчерпания.
// Идемпотентно: повтор после отказа удаляет то, что осталось.
func (a *Activity) Run(ctx context.Context) (domain.Stats, error) {
	var stats domain.Stats
	for {
		n, err := a.purger.DeleteExpired(ctx, BatchSize)
		if err != nil {
			return stats, fmt.Errorf("scheduler: очистка журнала действий организаций: %w", err)
		}
		stats.Items += n
		if n < BatchSize {
			return stats, nil
		}
		if err := ctx.Err(); err != nil {
			return stats, err
		}
	}
}
