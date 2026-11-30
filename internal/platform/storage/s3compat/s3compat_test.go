package s3compat_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/storage/s3compat"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

// Estes testes exercitam media.BlobStore num storage real compatível com S3,
// o RustFS. Nenhum pode depender de um detalhe específico dele.

func TestClient_Put_Stat_RoundTrip(t *testing.T) {
	client, bucket := testutil.NewStorage(t)
	ctx := context.Background()

	body := []byte("hello worker")
	require.NoError(t, client.Put(ctx, bucket, "hello.txt", bytes.NewReader(body), media.PutOptions{
		ContentType: "text/plain",
	}))

	info, err := client.Stat(ctx, bucket, "hello.txt")
	require.NoError(t, err)
	require.Equal(t, "hello.txt", info.Key)
	require.EqualValues(t, len(body), info.Size)
	require.NotEmpty(t, info.ETag)
}

func TestClient_Put_Get_RoundTrip(t *testing.T) {
	client, bucket := testutil.NewStorage(t)
	ctx := context.Background()

	body := []byte("hello worker, again")
	require.NoError(t, client.Put(ctx, bucket, "hello.txt", bytes.NewReader(body), media.PutOptions{}))

	r, err := client.Get(ctx, bucket, "hello.txt")
	require.NoError(t, err)
	defer func() { _ = r.Close() }()

	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, body, got)
}

func TestClient_Get_ObjectNotFound(t *testing.T) {
	client, bucket := testutil.NewStorage(t)

	_, err := client.Get(context.Background(), bucket, "does/not/exist.txt")

	require.ErrorIs(t, err, media.ErrObjectNotFound)
}

func TestClient_Stat_ObjectNotFound(t *testing.T) {
	client, bucket := testutil.NewStorage(t)

	_, err := client.Stat(context.Background(), bucket, "does/not/exist.txt")

	require.ErrorIs(t, err, media.ErrObjectNotFound)
}

func TestClient_List_ReturnsEveryObjectUnderPrefix(t *testing.T) {
	client, bucket := testutil.NewStorage(t)
	ctx := context.Background()

	for _, key := range []string{"clips/a/1.txt", "clips/a/2.txt", "clips/b/1.txt"} {
		require.NoError(t, client.Put(ctx, bucket, key, bytes.NewReader([]byte("x")), media.PutOptions{}))
	}

	objects, err := client.List(ctx, bucket, "clips/a/")

	require.NoError(t, err)
	require.Len(t, objects, 2)
}

func TestClient_DeletePrefix_RemovesEverythingUnderIt(t *testing.T) {
	client, bucket := testutil.NewStorage(t)
	ctx := context.Background()

	for _, key := range []string{"ingest/x/source.mp4", "ingest/x/extra.txt", "ingest/y/source.mp4"} {
		require.NoError(t, client.Put(ctx, bucket, key, bytes.NewReader([]byte("x")), media.PutOptions{}))
	}

	require.NoError(t, client.DeletePrefix(ctx, bucket, "ingest/x/"))

	remaining, err := client.List(ctx, bucket, "ingest/")
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	require.Equal(t, "ingest/y/source.mp4", remaining[0].Key)
}

func TestClient_DeletePrefix_PaginatesBeyondOnePage(t *testing.T) {
	client, bucket := testutil.NewStorage(t)
	ctx := context.Background()

	// ListObjectsV2 devolve até 1000 chaves por página; DeletePrefix não pode
	// parar na primeira.
	const n = 1100
	for i := range n {
		key := fmt.Sprintf("bulk/%04d.txt", i)
		require.NoError(t, client.Put(ctx, bucket, key, bytes.NewReader([]byte("x")), media.PutOptions{}))
	}

	require.NoError(t, client.DeletePrefix(ctx, bucket, "bulk/"))

	remaining, err := client.List(ctx, bucket, "bulk/")
	require.NoError(t, err)
	require.Empty(t, remaining)
}

func TestClient_PublicURL_IsBuiltFromTheConfiguredBaseNotTheEndpoint(t *testing.T) {
	client := s3compat.NewClient(s3compat.Config{
		Endpoint:      "http://internal-s3.example:9000",
		PathStyle:     true,
		PublicBaseURL: "https://cdn.example",
	})

	require.Equal(t, "https://cdn.example/clips/x/poster.jpg", client.PublicURL("media", "clips/x/poster.jpg"))
}
