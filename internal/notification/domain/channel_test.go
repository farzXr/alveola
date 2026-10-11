package domain

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

// FR-28b, US-610: удалить можно любой канал, кроме адреса учётной записи
// (решение Р-6) и последнего подтверждённого канала доставки критических
// оповещений; неподтверждённый удаляется всегда; канала нет среди
// действующих — «не найдено».
func TestCheckRemoval(t *testing.T) {
	t.Parallel()
	ch := func(kind Channel, st VerificationStatus) ContactChannel {
		return ContactChannel{ID: uuid.New(), Channel: kind, Status: st}
	}
	email := ch(ChannelEmail, StatusVerified)
	push := ch(ChannelPush, StatusVerified)
	push2 := ch(ChannelPush, StatusVerified)
	pending := ch(ChannelPush, StatusPending)

	assert.NoError(t, CheckRemoval([]ContactChannel{email, push}, push.ID), "два канала — один удаляется")
	assert.ErrorIs(t, CheckRemoval([]ContactChannel{email, push}, email.ID), ErrAccountEmailChannel)
	assert.ErrorIs(t, CheckRemoval([]ContactChannel{push, pending}, push.ID), ErrLastCriticalChannel,
		"неподтверждённый критические оповещения не доставляет")
	assert.NoError(t, CheckRemoval([]ContactChannel{push, push2}, push.ID))
	assert.NoError(t, CheckRemoval([]ContactChannel{push, pending}, pending.ID), "неподтверждённый — всегда")
	assert.ErrorIs(t, CheckRemoval([]ContactChannel{email, push}, uuid.New()), ErrChannelNotFound)
	revoked := ch(ChannelPush, StatusRevoked)
	assert.ErrorIs(t, CheckRemoval([]ContactChannel{email, revoked}, revoked.ID), ErrChannelNotFound)
	assert.ErrorIs(t, CheckRemoval([]ContactChannel{revoked, push}, push.ID), ErrLastCriticalChannel,
		"отозванный не в счёт")
}
