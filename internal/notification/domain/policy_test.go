package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// EN-R2.7c (08, раздел 5.7, мера 3): настройки нет — push разрешён, только
// если в организации уже есть подписки (до выключателя), иначе первая
// подписка ждёт владельца; настройка есть — её значение.
func TestPushAllowed(t *testing.T) {
	t.Parallel()
	assert.NoError(t, PushAllowed(nil, true))
	assert.ErrorIs(t, PushAllowed(nil, false), ErrPushNotEnabled)
	assert.NoError(t, PushAllowed(&PushPolicy{Enabled: true}, false))
	assert.ErrorIs(t, PushAllowed(&PushPolicy{Enabled: false}, true), ErrPushDisabled)
}

// G2-36 (R2.7.3): запись журнала push несёт снимок провайдера канала, у
// записи почты провайдера нет.
func TestNewAlertDelivery_PushProviderSnapshot(t *testing.T) {
	t.Parallel()
	ref := AlertRef{AlertID: uuid.New(), TenantID: uuid.New(), TriggeredAt: time.Now()}
	push := NewAlertDelivery(uuid.New(), ref, uuid.New(), ContactChannel{ID: uuid.New(), Channel: ChannelPush,
		PushProvider: PushRuStore, MaskedAddress: "RuStore …abcd"})
	assert.Equal(t, PushRuStore, push.PushProvider)
	assert.Equal(t, "RuStore …abcd", push.AddressMasked)
	email := NewAlertDelivery(uuid.New(), ref, uuid.New(), ContactChannel{ID: uuid.New(), Channel: ChannelEmail})
	assert.Empty(t, email.PushProvider)
}
