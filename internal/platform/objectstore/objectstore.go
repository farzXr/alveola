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
