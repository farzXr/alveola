package grpcconv

import (
	"testing"

	"github.com/stretchr/testify/assert"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/notifications/v1"
)

// sweep проверяет таблицу по перечню значений контракта: новое значение
// .proto без строки в таблице роняет тест, а не превращается молча в
// UNSPECIFIED.
func sweep[W ~int32](t *testing.T, names map[int32]string, roundTrip func(W) W) {
	t.Helper()
	for num, name := range names {
		if num == 0 {
			continue
		}
		assert.Equal(t, W(num), roundTrip(W(num)), name)
	}
}

func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	sweep(t, commonv1.Channel_name, func(w commonv1.Channel) commonv1.Channel { return channels.Wire(channels.Port(w)) })
	sweep(t, commonv1.PushProvider_name, func(w commonv1.PushProvider) commonv1.PushProvider { return providers.Wire(providers.Port(w)) })
	sweep(t, v1.VerificationStatus_name, func(w v1.VerificationStatus) v1.VerificationStatus {
		return verifications.Wire(verifications.Port(w))
	})
	sweep(t, v1.DeliveryStatus_name, func(w v1.DeliveryStatus) v1.DeliveryStatus { return statuses.Wire(statuses.Port(w)) })
	sweep(t, v1.SuppressionReason_name, func(w v1.SuppressionReason) v1.SuppressionReason { return reasons.Wire(reasons.Port(w)) })
}
