package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func bound(tenantStatus TenantStatus) *Head {
	return &Head{
		DeviceID:          uuid.New(),
		TenantID:          uuid.New(),
		SiteID:            uuid.New(),
		Status:            StatusBound,
		BindingGeneration: 3,
		TenantStatus:      tenantStatus,
		RetentionDays:     14,
	}
}

// Перечень причин отказа — общий контракт (10b/03-device-validator.puml,
// failureMapping; 06-data-contracts.md, раздел 3.8).
func TestResolve_FailureMapping(t *testing.T) {
	t.Parallel()
	blocked := bound(TenantStatusActive)
	blocked.Status = StatusBlocked
	unbound := &Head{DeviceID: uuid.New(), Status: StatusProvisioned, BindingGeneration: 0}
	wasBound := &Head{DeviceID: uuid.New(), Status: StatusUnbound, BindingGeneration: 2}

	for name, tc := range map[string]struct {
		head    *Head
		failure FailureClass
	}{
		"нет в реестре":                    {nil, FailureDeviceUnknown},
		"заблокировано платформой":         {blocked, FailureDeviceBlocked},
		"сертификат выпущен, не привязано": {unbound, FailureDeviceUnbound},
		"отвязано":                         {wasBound, FailureDeviceUnbound},
		"неоплата":                         {bound("SUSPENDED_NONPAYMENT"), FailureTenantSuspended},
		"ожидает удаления":                 {bound("PENDING_DELETION"), FailureTenantSuspended},
		"не подтверждена":                  {bound("PENDING_VERIFICATION"), FailureTenantSuspended},
		"административная блокировка":      {bound(TenantStatusBlockedAdmin), FailureTenantBlocked},
	} {
		r := Resolve(tc.head)
		assert.False(t, r.Valid, name)
		assert.Equal(t, tc.failure, r.Failure, name)
		assert.Equal(t, ResolutionCacheTTL, r.CacheTTL, name)
		assert.Zero(t, r.RetentionDays, "%s: срок хранения только у принятого устройства", name)
		assert.Equal(t, uuid.Nil, r.SiteID, name)
	}
}

func TestResolve_ValidCarriesBinding(t *testing.T) {
	t.Parallel()
	// «Ожидает оплаты» (R0.4.4): приём показаний продолжается
	// (14-pricing-model.md, раздел 3).
	for _, status := range []TenantStatus{TenantStatusTrial, TenantStatusActive, TenantStatusPendingPayment} {
		h := bound(status)
		r := Resolve(h)
		require.True(t, r.Valid, status)
		assert.Equal(t, FailureNone, r.Failure)
		assert.Equal(t, h.TenantID, r.TenantID)
		assert.Equal(t, h.SiteID, r.SiteID)
		assert.Equal(t, int32(14), r.RetentionDays)
		assert.Equal(t, int64(3), r.BindingGeneration)
		assert.Equal(t, 60*time.Second, r.CacheTTL, "06, раздел 2.2: кэш на 60 с")
	}
}

// Отказ по организации сохраняет организацию: она известна и нужна
// журналам; отказ по устройству — нет: организации у него нет либо она
// уже не его.
func TestResolve_TenantKnownOnTenantFailure(t *testing.T) {
	t.Parallel()
	h := bound("SUSPENDED_NONPAYMENT")
	assert.Equal(t, h.TenantID, Resolve(h).TenantID)

	blocked := bound(TenantStatusActive)
	blocked.Status = StatusBlocked
	assert.Equal(t, uuid.Nil, Resolve(blocked).TenantID)
	assert.Equal(t, int64(3), Resolve(blocked).BindingGeneration, "номер привязки нужен кэшу и при отказе")
}

func TestNewBoundDevice(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 1, 9, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	id, tenant := uuid.New(), uuid.New()
	d, err := NewBoundDevice(id, " SN-0001 ", tenant, TenantStatusTrial, 14, now)
	require.NoError(t, err)
	assert.Equal(t, Device{
		ID: id, TenantID: tenant, Serial: "SN-0001", Status: StatusBound,
		TenantStatus: TenantStatusTrial, RequestedTelemetryIntervalSec: 30,
		BindingGeneration: 1, RetentionDays: 14,
		ProvisionedAt: now.UTC(), BoundAt: now.UTC(),
	}, d)

	_, err = NewBoundDevice(id, " ", tenant, TenantStatusTrial, 14, now)
	require.ErrorIs(t, err, ErrInvalidSerial)
	_, err = NewBoundDevice(id, "SN", tenant, "SUSPENDED_NONPAYMENT", 14, now)
	require.ErrorIs(t, err, ErrTenantNotOperational)
	_, err = NewBoundDevice(id, "SN", tenant, TenantStatusPendingPayment, 14, now)
	require.ErrorIs(t, err, ErrTenantNotOperational, "в «ожидает оплаты» новые устройства не добавляются")
}
