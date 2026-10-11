// Package exportlink — подписанные ссылки на архивы выгрузки данных
// организации (R1.5.2; FR-46: «ссылка с ограниченным сроком»). Заявка
// хранит адрес архива s3://бакет/ключ, а ссылку Gateway выдаёт при каждом
// чтении заявки: действующей ссылки нет ни в базе, ни в её резервных
// копиях, и пересланная ссылка перестаёт работать через минуты.
package exportlink

import (
	"context"
	"errors"
	"strings"
	"time"

	"alveola/internal/platform/objectstore"
)

// ErrForeignURI — адрес не указывает на бакет архивов.
var ErrForeignURI = errors.New("exportlink: адрес архива не из бакета выгрузок")

// Links — ссылки на объекты бакета архивов.
type Links struct {
	bucket *objectstore.Bucket
	ttl    time.Duration
}

// New — ссылки на объекты бакета b со сроком ttl (datalifecycle.link_ttl).
func New(b *objectstore.Bucket, ttl time.Duration) *Links { return &Links{bucket: b, ttl: ttl} }

// Link — подписанная ссылка на архив по адресу заявки uri. Срок ссылки —
// меньшее из ttl и остатка срока хранения архива until.
func (l *Links) Link(ctx context.Context, uri string, until time.Time) (string, error) {
	key, ok := strings.CutPrefix(uri, "s3://"+l.bucket.Name()+"/")
	if !ok || key == "" {
		return "", ErrForeignURI
	}
	ttl := l.ttl
	if left := time.Until(until); left < ttl {
		ttl = left
	}
	if ttl < time.Second {
		return "", nil
	}
	return l.bucket.PresignGet(ctx, key, ttl)
}
