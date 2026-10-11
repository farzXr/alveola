package msgbus

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestPartitionKey(t *testing.T) {
	t.Parallel()
	tenant := uuid.MustParse("0192f0a0-0000-7000-8000-000000000001")
	device := uuid.MustParse("0192f0a0-0000-7000-8000-000000000002")
	assert.Equal(t, tenant.String()+":"+device.String(), PartitionKey(tenant, device))
	assert.Equal(t, tenant.String(), PartitionKey(tenant, uuid.Nil), "событие без устройства — ключ организации")
}

func TestSubscription_Validate(t *testing.T) {
	t.Parallel()
	h := func(context.Context, Event) error { return nil }
	assert.NoError(t, Subscription{Topic: "alerts.events.v1", Consumer: "notification.alerts", Handler: h}.Validate())
	for name, s := range map[string]Subscription{
		"нет топика":             {Consumer: "c", Handler: h},
		"нет обработчика":        {Topic: "t", Consumer: "c"},
		"нет имени":              {Topic: "t", Handler: h},
		"имя с пробелом":         {Topic: "t", Consumer: "notification alerts", Handler: h},
		"имя с заглавной буквой": {Topic: "t", Consumer: "Notification", Handler: h},
	} {
		assert.ErrorIs(t, s.Validate(), ErrInvalidSubscription, name)
	}
}
