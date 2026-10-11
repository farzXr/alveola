//go:build isolation

package isolation

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// Детектор различимости на синтетических выборках с шумом, похожим на
// время ответа под нагрузкой CI: основа 3 мс, экспоненциальный хвост со
// средним 1 мс, медленный дрейф среды до +2 мс и редкие паузы 30–80 мс.
// Одинаковые распределения — неразличимы при любом зерне; сдвиг на
// лишний обмен с базой (+1,5 мс) — различим; сдвиг в 100 мкс (чтение
// строки, отброшенной RLS) — ниже практического порога.
func TestTimingDetector(t *testing.T) {
	t.Parallel()
	sample := func(rng *rand.Rand, shift time.Duration) ([]time.Duration, []time.Duration) {
		foreign := make([]time.Duration, timingPairs)
		missing := make([]time.Duration, timingPairs)
		noise := func(i int) time.Duration {
			d := 3*time.Millisecond + time.Duration(rng.ExpFloat64()*float64(time.Millisecond))
			d += time.Duration(float64(2*time.Millisecond) * float64(i) / timingPairs) // дрейф
			if rng.IntN(50) == 0 {
				d += time.Duration(30+rng.IntN(50)) * time.Millisecond // пауза
			}
			return d
		}
		for i := range timingPairs {
			foreign[i] = noise(i) + shift
			missing[i] = noise(i)
		}
		return foreign, missing
	}
	for seed := range uint64(50) {
		// #nosec G404 -- воспроизводимые синтетические выборки, не секрет
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		f, m := sample(rng, 0)
		v := compareTimings(f, m)
		assert.False(t, v.Distinguishable(), "зерно %d, одинаковые распределения: %s", seed, v)
		f, m = sample(rng, 1500*time.Microsecond)
		v = compareTimings(f, m)
		assert.True(t, v.Distinguishable(), "зерно %d, лишний обмен с базой: %s", seed, v)
		f, m = sample(rng, 100*time.Microsecond)
		v = compareTimings(f, m)
		assert.False(t, v.Distinguishable(), "зерно %d, сдвиг ниже порога: %s", seed, v)
	}
}

// Шаг 4, время ответа: для каждой операции над ресурсом по прямому
// идентификатору (directProbes) время ответа для ресурса tenant-B
// статистически неотличимо от времени для несуществующего ресурса
// (метод и порог — timing_test.go). Тест не параллельный: Go запускает
// параллельные тесты пакета после последовательных, и замеры не делят
// процессор с остальным набором.
func TestStep4_ResponseTimeIsIndistinguishable(t *testing.T) {
	s := newStack(t, rolesReal)
	// #nosec G404 -- порядок запросов в паре, не секрет
	rng := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 1))
	measure := func(p probe, id string) time.Duration {
		start := time.Now()
		r := p.do(t, s, id)
		elapsed := time.Since(start)
		assert.Equal(t, 404, r.status, "%s: %s", p.name, r.body)
		return elapsed
	}
	for _, p := range directProbes() {
		foreignID := p.foreign(s).String()
		foreign := make([]time.Duration, 0, timingPairs)
		missing := make([]time.Duration, 0, timingPairs)
		for i := range timingWarmupPairs + timingPairs {
			missingID := uuid.NewString()
			var f, m time.Duration
			if rng.IntN(2) == 0 {
				f = measure(p, foreignID)
				m = measure(p, missingID)
			} else {
				m = measure(p, missingID)
				f = measure(p, foreignID)
			}
			if i >= timingWarmupPairs {
				foreign = append(foreign, f)
				missing = append(missing, m)
			}
		}
		v := compareTimings(foreign, missing)
		t.Logf("%s: %s", p.name, v)
		assert.False(t, v.Distinguishable(), "ТАЙМИНГ: время ответа для ресурса tenant-B выдаёт его существование — %s: %s",
			p.name, v)
	}
}
