// Package objectstore — S3-совместимое объектное хранилище (C4 L2 09b,
// object_storage; R1.2.1): Selectel в staging и prod, RustFS в dev и
// тестах. Клиент — github.com/minio/minio-go/v7 (Apache-2.0): подпись
// запросов AWS Signature V4 и потоковая загрузка без собственной
// реализации протокола.
//
// Пакет не знает, что хранится: ключи объектов и бакет выбирает модуль
// (образы прошивок — internal/device/provisioning/app/ota).
package objectstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"alveola/internal/platform/config"
)

// ErrNotFound — объекта с таким ключом нет.
var ErrNotFound = errors.New("objectstore: объекта нет")

// ErrDisabled — хранилище не настроено (objectstore.endpoint пуст).
var ErrDisabled = errors.New("objectstore: хранилище не настроено (objectstore.endpoint)")

// Bucket — один бакет хранилища.
type Bucket struct {
	c    *minio.Client
	name string
}

// Open — бакет name хранилища из раздела objectstore. Пустой Endpoint —
// ErrDisabled. Существование бакета не проверяется: в staging и prod его
// создаёт администратор (с версионированием и блокировкой объектов), а
// проверку при запуске — Check.
func Open(cfg config.ObjectStore, name string) (*Bucket, error) {
	if cfg.Endpoint == "" {
		return nil, ErrDisabled
	}
	c, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey.Reveal(), ""),
		Secure: cfg.TLS,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("objectstore: клиент %s: %w", cfg.Endpoint, err)
	}
	return &Bucket{c: c, name: name}, nil
}

// Name — имя бакета.
func (b *Bucket) Name() string { return b.name }

// Check — бакет существует и доступен ключом процесса.
func (b *Bucket) Check(ctx context.Context) error {
	ok, err := b.c.BucketExists(ctx, b.name)
	if err != nil {
		return fmt.Errorf("objectstore: бакет %s: %w", b.name, err)
	}
	if !ok {
		return fmt.Errorf("objectstore: бакета %s нет", b.name)
	}
	return nil
}

// Create создаёт бакет, если его нет (dev и тесты; в кластере бакет
// создаёт администратор).
func (b *Bucket) Create(ctx context.Context) error {
	ok, err := b.c.BucketExists(ctx, b.name)
	if err != nil {
		return fmt.Errorf("objectstore: бакет %s: %w", b.name, err)
	}
	if ok {
		return nil
	}
	if err := b.c.MakeBucket(ctx, b.name, minio.MakeBucketOptions{}); err != nil {
		return fmt.Errorf("objectstore: создание бакета %s: %w", b.name, err)
	}
	return nil
}

// Put записывает объект key размером size. Content-MD5 передаётся всегда:
// бакет с блокировкой объектов (Object Lock) без контрольной суммы запись
// отклоняет.
func (b *Bucket) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	_, err := b.c.PutObject(ctx, b.name, key, r, size, minio.PutObjectOptions{
		ContentType:    contentType,
		SendContentMd5: true,
	})
	if err != nil {
		return fmt.Errorf("objectstore: запись %s/%s: %w", b.name, key, err)
	}
	return nil
}

// Get открывает объект key на чтение и возвращает его размер; нет
// объекта — ErrNotFound. Поток закрывает вызывающий.
func (b *Bucket) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	obj, err := b.c.GetObject(ctx, b.name, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, fmt.Errorf("objectstore: чтение %s/%s: %w", b.name, key, err)
	}
	st, err := obj.Stat()
	if err != nil {
		_ = obj.Close() //nolint:errcheck // объект не открыт: закрывать нечего, ошибка — в Stat
		if minio.ToErrorResponse(err).Code == minio.NoSuchKey {
			return nil, 0, fmt.Errorf("%w: %s/%s", ErrNotFound, b.name, key)
		}
		return nil, 0, fmt.Errorf("objectstore: чтение %s/%s: %w", b.name, key, err)
	}
	return obj, st.Size, nil
}

// StreamPartSize — размер части многочастной загрузки потока неизвестной
// длины (PutStream). Без явного размера minio-go берёт часть под
// наибольший объект S3 (5 ТиБ / 10000 частей ≈ 512 МиБ) и держит её в
// памяти целиком.
const StreamPartSize = 16 << 20

// PutStream записывает объект key из потока неизвестной длины (архив
// выгрузки данных, R1.5.2): многочастная загрузка частями StreamPartSize;
// Content-MD5 — у каждой части.
func (b *Bucket) PutStream(ctx context.Context, key string, r io.Reader, contentType string) (int64, error) {
	info, err := b.c.PutObject(ctx, b.name, key, r, -1, minio.PutObjectOptions{
		ContentType:    contentType,
		SendContentMd5: true,
		PartSize:       StreamPartSize,
	})
	if err != nil {
		return 0, fmt.Errorf("objectstore: запись %s/%s: %w", b.name, key, err)
	}
	return info.Size, nil
}

// Remove удаляет объект key; объекта нет — не ошибка (удаление
// идемпотентно: шаги заданий повторяются).
func (b *Bucket) Remove(ctx context.Context, key string) error {
	if err := b.c.RemoveObject(ctx, b.name, key, minio.RemoveObjectOptions{}); err != nil {
		if minio.ToErrorResponse(err).Code == minio.NoSuchKey {
			return nil
		}
		return fmt.Errorf("objectstore: удаление %s/%s: %w", b.name, key, err)
	}
	return nil
}

// PresignGet — подписанная ссылка на чтение объекта key, действующая ttl
// (AWS Signature V4: не больше 7 суток). Ссылка ведёт на адрес хранилища
// из objectstore.endpoint — клиент скачивает объект напрямую, минуя
// приложение.
func (b *Bucket) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	u, err := b.c.PresignedGetObject(ctx, b.name, key, ttl, url.Values{})
	if err != nil {
		return "", fmt.Errorf("objectstore: ссылка на %s/%s: %w", b.name, key, err)
	}
	return u.String(), nil
}

// RemovePrefix удаляет все объекты с ключом, начинающимся с prefix, и
// возвращает их число (архивы выгрузки организации при удалении её
// данных, R1.5.3). Объектов нет — ноль без ошибки.
func (b *Bucket) RemovePrefix(ctx context.Context, prefix string) (int, error) {
	n := 0
	for obj := range b.c.ListObjects(ctx, b.name, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			return n, fmt.Errorf("objectstore: перечень %s/%s: %w", b.name, prefix, obj.Err)
		}
		if err := b.Remove(ctx, obj.Key); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// List — ключи объектов, начинающихся с prefix, в порядке ключей
// (журнал уничтожений ключей организаций, R1.5.4).
func (b *Bucket) List(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	for obj := range b.c.ListObjects(ctx, b.name, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			return nil, fmt.Errorf("objectstore: перечень %s/%s: %w", b.name, prefix, obj.Err)
		}
		keys = append(keys, obj.Key)
	}
	return keys, nil
}
