package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Предел (FR-11a): добавление разрешено, пока занятое после него не
// больше предела; при 100 % блокируется только добавление нового.
func TestUsage_Allows(t *testing.T) {
	t.Parallel()
	u := Usage{Resource: QuotaUsers, Current: 4, Limit: 5}
	assert.True(t, u.Allows(1))
	assert.False(t, u.Allows(2))
	assert.False(t, u.Exhausted())
	full := Usage{Resource: QuotaUsers, Current: 5, Limit: 5}
	assert.False(t, full.Allows(1))
	assert.True(t, full.Exhausted())
	assert.True(t, full.Allows(0), "существующее продолжает работать")
	over := Usage{Resource: QuotaUsers, Current: 7, Limit: 5}
	assert.True(t, over.Exhausted(), "занятое сверх предела (предел уменьшился)")
	zero := Usage{Resource: QuotaSites, Current: 0, Limit: 0}
	assert.False(t, zero.Allows(1), "нулевой предел — законный: добавить нельзя")
}

// Порог предупреждения (FR-12; 14-pricing-model.md, раздел 4): 80 %
// включительно, в целых числах; ничего не занято — не предупреждение.
func TestUsage_NearLimitAndUtilization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		current, limit int32
		near           bool
		utilization    float64
	}{
		{8, 10, true, 0.8}, // US-202: Basic, 8 устройств из 10
		{7, 10, false, 0.7},
		{4, 5, true, 0.8},
		{3, 5, false, 0.6},
		{3, 3, true, 1},
		{2, 3, false, 2.0 / 3},
		{1, 1, true, 1},
		{0, 1, false, 0},
		{0, 0, false, 0},
		{1, 0, true, 1},
		{12, 10, true, 1.2},
	} {
		u := Usage{Resource: QuotaDevices, Current: tc.current, Limit: tc.limit}
		assert.Equal(t, tc.near, u.NearLimit(), "%d из %d", tc.current, tc.limit)
		assert.InDelta(t, tc.utilization, u.Utilization(), 1e-9, "%d из %d", tc.current, tc.limit)
	}
}

// Пояснение называет исчерпанный предел и его значение (US-214).
func TestQuotaDetail(t *testing.T) {
	t.Parallel()
	d := QuotaDetail(Usage{Resource: QuotaUsers, Current: 5, Limit: 5})
	assert.Contains(t, d, "по числу пользователей: занято 5 из 5")
	assert.Contains(t, d, "действующие приглашения")
	assert.Contains(t, QuotaDetail(Usage{Resource: QuotaSites, Current: 1, Limit: 1}), "по числу площадок: занято 1 из 1")
	assert.NotContains(t, QuotaDetail(Usage{Resource: QuotaDevices, Current: 5, Limit: 5}), "приглашения")
}
