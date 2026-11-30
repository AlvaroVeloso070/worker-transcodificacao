package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

func writeVideo(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte("conteúdo de teste"), 0o600))
	return path
}

func TestRun_WithoutCommand_ReturnsUsage(t *testing.T) {
	require.ErrorIs(t, run(context.Background(), nil, os.Stdout), errUsage)
}

func TestEnqueue_RejectsInvalidInputBeforeTouchingAnything(t *testing.T) {
	ctx := context.Background()

	// pool e storage nulos: qualquer acesso a eles causaria um panic.
	_, err := enqueue(ctx, nil, nil, "ingest", writeVideo(t, "lista.m3u8"), 0)
	require.ErrorIs(t, err, errUnsupportedExtension)

	_, err = enqueue(ctx, nil, nil, "ingest", writeVideo(t, "video.mp4"), -1)
	require.ErrorIs(t, err, errInvalidDuration)
}

func TestEnqueue_UploadsSourceAndCreatesClaimableJob(t *testing.T) {
	pool := testutil.NewDB(t)
	blobs, bucket := testutil.NewStorage(t)
	ctx := context.Background()

	result, err := enqueue(ctx, pool, blobs, bucket, writeVideo(t, "Video.MP4"), 5)
	require.NoError(t, err)

	_, err = blobs.Stat(ctx, bucket, result.SourceKey)
	require.NoError(t, err, "o vídeo precisa estar no storage")

	job, err := media.NewPostgresRepository(pool).ClaimTranscodeJob(ctx, "worker-teste", time.Minute)
	require.NoError(t, err)
	require.Equal(t, result.JobID, job.ID)
	require.Equal(t, result.ClipID, job.ClipID)
	require.Equal(t, result.SourceKey, job.SourceKey)
	require.Equal(t, "clips/"+result.ClipID.String()+"/", job.StoragePrefix)
	require.EqualValues(t, 5, job.DeclaredDurationSeconds)
}

func TestEnqueue_DatabaseFailure_RemovesUploadedSource(t *testing.T) {
	pool := testutil.NewDB(t)
	blobs, bucket := testutil.NewStorage(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `DROP TABLE transcode_jobs`)
	require.NoError(t, err)

	_, err = enqueue(ctx, pool, blobs, bucket, writeVideo(t, "video.mp4"), 0)
	require.Error(t, err)

	objects, err := blobs.List(ctx, bucket, "ingest/")
	require.NoError(t, err)
	require.Empty(t, objects, "o vídeo não pode sobrar no storage")
	var clips int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM clips`).Scan(&clips))
	require.Zero(t, clips, "a transação precisa desfazer o clipe")
}

func TestDeleteClip_OnlyFinishedClips_AndCanBeRepeated(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := context.Background()
	svc := media.NewService(media.NewPostgresRepository(pool), nil, media.ServiceConfig{
		IngestBucket: "ingest", MediaBucket: "media",
	})

	processing := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	require.ErrorIs(t, deleteClip(ctx, pool, svc, processing), errNotDeletable)
	require.ErrorIs(t, deleteClip(ctx, pool, svc, uuid.New()), errNotDeletable)

	published := testutil.NewClip().Build(t, pool)
	testutil.NewMedia(published).Insert(t, pool)
	require.NoError(t, deleteClip(ctx, pool, svc, published))
	require.NoError(t, deleteClip(ctx, pool, svc, published), "repetir o comando precisa funcionar")

	var deleted bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM clips WHERE id = $1`, published).Scan(&deleted))
	require.True(t, deleted)
	var prefixes int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(DISTINCT prefix) FROM media_deletions WHERE clip_id = $1 AND prefix = $2`,
		published, "clips/"+published.String()+"/",
	).Scan(&prefixes))
	require.Equal(t, 1, prefixes)
}
