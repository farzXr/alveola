// Package objstore — архивы выгрузки данных организации в объектном
// хранилище S3 (platform/objectstore; бакет datalifecycle.bucket).
package objstore

import (
	"context"
	"io"
	"strings"

	"alveola/internal/platform/objectstore"
	"alveola/internal/scheduler/app/datareq"
)

// Archives — datareq.Archives над бакетом архивов.
type Archives struct {
	bucket *objectstore.Bucket
}

var _ datareq.Archives = (*Archives)(nil)

// New — архивы в бакете b.
func New(b *objectstore.Bucket) *Archives { return &Archives{bucket: b} }

// contentType — архив выгрузки.
const contentType = "application/zip"

// Put — datareq.Archives.
func (a *Archives) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	return a.bucket.PutStream(ctx, key, r, contentType)
}

// Remove — datareq.Archives.
func (a *Archives) Remove(ctx context.Context, key string) error { return a.bucket.Remove(ctx, key) }

// RemovePrefix — datareq.Archives.
func (a *Archives) RemovePrefix(ctx context.Context, prefix string) (int, error) {
	return a.bucket.RemovePrefix(ctx, prefix)
}

// URI — datareq.Archives: s3://бакет/ключ.
func (a *Archives) URI(key string) string { return URI(a.bucket.Name(), key) }

// Key — datareq.Archives.
func (a *Archives) Key(uri string) (string, bool) { return KeyOf(a.bucket.Name(), uri) }

// URI — адрес объекта key бакета bucket.
func URI(bucket, key string) string { return "s3://" + bucket + "/" + key }

// KeyOf — ключ объекта по адресу uri, если адрес указывает на бакет bucket.
func KeyOf(bucket, uri string) (string, bool) {
	key, ok := strings.CutPrefix(uri, "s3://"+bucket+"/")
	return key, ok && key != ""
}
