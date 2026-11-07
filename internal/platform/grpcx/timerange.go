package grpcx

import (
	"errors"
	"time"

	commonv1 "alveola/gen/alveola/common/v1"
	"alveola/internal/platform/apperr"
)

// TimeRange — интервал alveola.common.v1.TimeRange: границы в RFC 3339 с
// долями секунды; нулевая граница — пустая строка (интервал открыт с этой
// стороны).
func TimeRange(from, to time.Time) *commonv1.TimeRange {
	return &commonv1.TimeRange{From: rfc3339(from), To: rfc3339(to)}
}

// ParseTimeRange — границы интервала; не RFC 3339 — BadRequest.
func ParseTimeRange(r *commonv1.TimeRange) (from, to time.Time, err error) {
	if from, err = parseRFC3339(r.GetFrom()); err != nil {
		return from, to, err
	}
	to, err = parseRFC3339(r.GetTo())
	return from, to, err
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseRFC3339(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, apperr.Wrap(apperr.BadRequest, errors.New("граница интервала не в RFC 3339"))
	}
	return t, nil
}
