package domain

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Тарифная таблица совпадает с 14-pricing-model.md, раздел 2.
func TestDefaultPlanCatalog_MatchesPricingTable(t *testing.T) {
	t.Parallel()
	c := DefaultPlanCatalog()
	for _, tc := range []struct {
		plan                                              Plan
		devices, rules, users, sites, retention, smsQuota int32
		siteRoles, fallback                               bool
		channels                                          []Channel
	}{
		{PlanTrial, 5, 3, 3, 1, 14, 0, false, false, []Channel{ChannelEmail, ChannelPush}},
		{PlanBasic, 10, 3, 5, 1, 90, 0, false, false, []Channel{ChannelEmail, ChannelPush}},
		{PlanPro, 100, 10, 30, 20, 365, 100, true, true, []Channel{ChannelEmail, ChannelSMS, ChannelPush}},
		{PlanEnterprise, 100, 30, 30, 20, 1825, 100, true, true, []Channel{ChannelEmail, ChannelSMS, ChannelPush}},
	} {
		eff, err := c.For(tc.plan, nil, now)
		require.NoError(t, err)
		assert.Equal(t, tc.plan, eff.Plan)
		assert.Equal(t, tc.devices, eff.Devices, "%s: устройства", tc.plan)
		assert.Equal(t, tc.rules, eff.RulesPerDevice, "%s: правила на устройство", tc.plan)
		assert.Equal(t, tc.users, eff.Users, "%s: пользователи", tc.plan)
		assert.Equal(t, tc.sites, eff.Sites, "%s: площадки", tc.plan)
		assert.Equal(t, tc.retention, eff.RetentionDays, "%s: срок хранения", tc.plan)
		assert.Equal(t, tc.smsQuota, eff.SMSQuotaPerMonth, "%s: квота SMS", tc.plan)
		assert.Equal(t, tc.siteRoles, eff.SiteRolesEnabled, "%s: роли площадки", tc.plan)
		assert.Equal(t, tc.fallback, eff.FallbackChannelEnabled, "%s: резервный канал", tc.plan)
		assert.Equal(t, tc.channels, eff.Channels, "%s: каналы", tc.plan)
		assert.False(t, eff.Overridden)
	}
}

// Отсутствие тарифа в таблице — отказ при запуске, а не нулевые пределы.
func TestNewPlanCatalog_RequiresEveryPlan(t *testing.T) {
	t.Parallel()
	_, err := NewPlanCatalog(map[Plan]Limits{PlanTrial: {Devices: 5}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "BASIC")
}

func ptr(v int32) *int32 { return &v }

// Расширение перекрывает тариф по полям; незаданное поле не меняет
// предел; заданный ноль — законный предел, а не «не задано».
func TestFor_OverrideAppliesPerField(t *testing.T) {
	t.Parallel()
	expires := now.Add(30 * 24 * time.Hour)
	eff, err := DefaultPlanCatalog().For(PlanBasic, &LimitOverride{
		DeviceLimit: ptr(40),
		SiteLimit:   ptr(0),
		ReasonCode:  "PILOT",
		ExpiresAt:   expires,
	}, now)
	require.NoError(t, err)
	assert.True(t, eff.Overridden)
	assert.Equal(t, expires, eff.OverrideExpiresAt)
	assert.Equal(t, int32(40), eff.Devices, "предел устройств переопределён")
	assert.Equal(t, int32(0), eff.Sites, "ноль — законное значение расширения")
	assert.Equal(t, int32(5), eff.Users, "незаданное поле — предел тарифа")
	assert.Equal(t, int32(90), eff.RetentionDays)
}

// Истёкшее расширение и расширение без срока не действуют
// (10e/07-quota-service.puml, overrideExpiryRule).
func TestFor_ExpiredOrOpenEndedOverrideIgnored(t *testing.T) {
	t.Parallel()
	c := DefaultPlanCatalog()
	for name, o := range map[string]*LimitOverride{
		"истёк":           {DeviceLimit: ptr(40), ExpiresAt: now.Add(-time.Second)},
		"истекает сейчас": {DeviceLimit: ptr(40), ExpiresAt: now},
		"без срока":       {DeviceLimit: ptr(40)},
	} {
		eff, err := c.For(PlanBasic, o, now)
		require.NoError(t, err, name)
		assert.False(t, eff.Overridden, name)
		assert.Equal(t, int32(10), eff.Devices, name)
		assert.True(t, eff.OverrideExpiresAt.IsZero(), name)
	}
}

// Каналы возвращаются копией: изменение ответа не портит таблицу.
func TestFor_ChannelsAreCopied(t *testing.T) {
	t.Parallel()
	c := DefaultPlanCatalog()
	eff, err := c.For(PlanTrial, nil, now)
	require.NoError(t, err)
	eff.Channels[0] = ChannelSMS
	again, err := c.For(PlanTrial, nil, now)
	require.NoError(t, err)
	assert.Equal(t, ChannelEmail, again.Channels[0])
}

func TestFor_UnknownPlan(t *testing.T) {
	t.Parallel()
	_, err := DefaultPlanCatalog().For(Plan("GOLD"), nil, now)
	require.ErrorIs(t, err, ErrUnknownPlan)
}
