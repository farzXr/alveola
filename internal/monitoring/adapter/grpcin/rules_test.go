package grpcin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	monitoringrulesv1 "alveola/gen/alveola/monitoringrules/v1"
	"alveola/internal/monitoring/port"
)

// G5-07: вызывающий по gRPC может сказать и «по умолчанию», и «ноль»;
// прежний клиент без новых полей получает умолчание, а не выдержку 0.
func TestNoiseSettings(t *testing.T) {
	t.Parallel()
	roundTrip := func(t *testing.T, in *monitoringrulesv1.CreateRuleRequest) port.CreateRuleRequest {
		t.Helper()
		b, err := proto.Marshal(in)
		require.NoError(t, err)
		var out monitoringrulesv1.CreateRuleRequest
		require.NoError(t, proto.Unmarshal(b, &out))
		var req port.CreateRuleRequest
		NoiseSettings(&out, &req)
		return req
	}

	t.Run("не задано — умолчание, а не ноль", func(t *testing.T) {
		t.Parallel()
		req := roundTrip(t, &monitoringrulesv1.CreateRuleRequest{})
		assert.Nil(t, req.HysteresisValue)
		assert.Nil(t, req.ForDurationSec)
		assert.Nil(t, req.RepeatIntervalSec)
	})
	t.Run("явный ноль новых полей сохраняется", func(t *testing.T) {
		t.Parallel()
		req := roundTrip(t, &monitoringrulesv1.CreateRuleRequest{
			HysteresisOverride: proto.Float64(0), ForDurationOverrideSec: proto.Int32(0), RepeatIntervalOverrideSec: proto.Int32(0)})
		require.NotNil(t, req.HysteresisValue)
		require.NotNil(t, req.ForDurationSec)
		require.NotNil(t, req.RepeatIntervalSec)
		assert.Zero(t, *req.HysteresisValue)
		assert.Zero(t, *req.ForDurationSec, "срабатывание на первом показании")
		assert.Zero(t, *req.RepeatIntervalSec, "без напоминаний")
	})
	t.Run("прежний клиент: значимые значения читаются", func(t *testing.T) {
		t.Parallel()
		//nolint:staticcheck // устаревшие поля — предмет проверки
		req := roundTrip(t, &monitoringrulesv1.CreateRuleRequest{HysteresisValue: 950, ForDurationSec: 120, RepeatIntervalSec: 600})
		assert.InDelta(t, 950, *req.HysteresisValue, 0)
		assert.Equal(t, int32(120), *req.ForDurationSec)
		assert.Equal(t, int32(600), *req.RepeatIntervalSec)
	})
	t.Run("новое поле важнее прежнего", func(t *testing.T) {
		t.Parallel()
		//nolint:staticcheck // устаревшие поля — предмет проверки
		req := roundTrip(t, &monitoringrulesv1.CreateRuleRequest{ForDurationSec: 120, ForDurationOverrideSec: proto.Int32(0)})
		assert.Zero(t, *req.ForDurationSec)
	})
}
