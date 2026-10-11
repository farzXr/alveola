//go:build integration

package objectstore_test

import (
	"bytes"
	"io"
	"os"
	"testing"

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

func TestOpen_Disabled(t *testing.T) {
	t.Parallel()
	_, err := objectstore.Open(config.ObjectStore{}, "x")
	require.ErrorIs(t, err, objectstore.ErrDisabled)
}
