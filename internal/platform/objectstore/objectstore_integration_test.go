//go:build integration

package objectstore_test

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/objectstore"
	"alveola/internal/platform/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m)) }

// Запись и чтение объекта, отсутствующий объект — ErrNotFound, проверка
// бакета.
func TestBucket_PutGet(t *testing.T) {
	t.Parallel()
	s := testkit.ObjectStore(t)
	b, err := objectstore.Open(s.Config(), s.Bucket)
	require.NoError(t, err)
	require.NoError(t, b.Check(t.Context()))

	data := bytes.Repeat([]byte("alveola"), 100_000)
	require.NoError(t, b.Put(t.Context(), "firmware/0.3.0/a.bin", bytes.NewReader(data), int64(len(data)),
		"application/octet-stream"))
	r, size, err := b.Get(t.Context(), "firmware/0.3.0/a.bin")
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Close()) }()
	assert.Equal(t, int64(len(data)), size)
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, data, got)

	_, _, err = b.Get(t.Context(), "firmware/none.bin")
	require.ErrorIs(t, err, objectstore.ErrNotFound)

	missing, err := objectstore.Open(s.Config(), "no-such-bucket-r121")
	require.NoError(t, err)
	require.Error(t, missing.Check(t.Context()))
}

// Поток неизвестной длины больше части многочастной загрузки (архив
// выгрузки, R1.5.2), подписанная ссылка на чтение — скачивается без ключа
// хранилища; удаление идемпотентно; ссылка на удалённый объект — 404.
func TestBucket_StreamPresignRemove(t *testing.T) {
	t.Parallel()
	s := testkit.ObjectStore(t)
	b, err := objectstore.Open(s.Config(), s.Bucket)
	require.NoError(t, err)

	data := bytes.Repeat([]byte("export"), objectstore.StreamPartSize/6+1000)
	pr, pw := io.Pipe()
	go func() {
		_, err := pw.Write(data)
		_ = pw.CloseWithError(err) //nolint:errcheck // ошибка — у читателя
	}()
	size, err := b.PutStream(t.Context(), "exports/t/r.zip", pr, "application/zip")
	require.NoError(t, err)
	assert.Equal(t, int64(len(data)), size)

	link, err := b.PresignGet(t.Context(), "exports/t/r.zip", time.Minute)
	require.NoError(t, err)
	get := func() (int, []byte) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link, http.NoBody)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { require.NoError(t, resp.Body.Close()) }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, body
	}
	status, body := get()
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, data, body)

	require.NoError(t, b.Remove(t.Context(), "exports/t/r.zip"))
	require.NoError(t, b.Remove(t.Context(), "exports/t/r.zip"), "повторное удаление")
	status, _ = get()
	assert.Equal(t, http.StatusNotFound, status)
}

func TestOpen_Disabled(t *testing.T) {
	t.Parallel()
	_, err := objectstore.Open(config.ObjectStore{}, "x")
	require.ErrorIs(t, err, objectstore.ErrDisabled)
}
