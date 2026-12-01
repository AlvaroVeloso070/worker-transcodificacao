package main

import (
	"bytes"
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

// Testes com dois workers reais disputando jobs no mesmo Postgres. Os casos
// que só precisam simular um worker parado ficam em
// transcode_runner_test.go.

// Dois TranscodeRunners disputando os mesmos jobs nunca podem pegar o mesmo,
// e todos os jobs precisam terminar em 'ready'.
func TestTranscodeRunner_TwoRunners_ConcurrentClaim_EveryJobProcessedExactlyOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	pool := testutil.NewDB(t)
	blobs, ingestBucket := testutil.NewStorage(t)
	mediaBucket := "test-media-" + uuid.NewString()[:8]
	ctx := context.Background()
	require.NoError(t, blobs.CreateBucketIfNotExists(ctx, mediaBucket))

	repo := media.NewPostgresRepository(pool)
	mediaSvc := media.NewService(repo, blobs, media.ServiceConfig{
		IngestBucket:           ingestBucket,
		MediaBucket:            mediaBucket,
		TranscodeLeaseDuration: 30 * time.Minute,
	})

	sourceBytes, err := os.ReadFile(fixtureMP4)
	require.NoError(t, err)

	const jobCount = 4
	clipIDs := make([]uuid.UUID, jobCount)
	for i := range clipIDs {
		clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
		sourceKey := "ingest/" + clipID.String() + "/source.mp4"
		testutil.NewMedia(clipID).
			WithStatus("queued").
			WithDurationSeconds(5).
			WithSourceKey(sourceKey).
			Insert(t, pool)
		_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
		require.NoError(t, err)
		require.NoError(t, blobs.Put(ctx, ingestBucket, sourceKey, bytes.NewReader(sourceBytes), media.PutOptions{}))
		clipIDs[i] = clipID
	}

	newRunner := func() *TranscodeRunner {
		return NewTranscodeRunner(
			pool, mediaSvc, blobs,
			transcode.NewProber(testFFprobePath()), transcode.NewEncoder(testFFmpegPath()),
			TranscodeRunnerConfig{
				IngestBucket:         ingestBucket,
				MediaBucket:          mediaBucket,
				ScratchDir:           t.TempDir(),
				Concurrency:          1,
				MinFreeBytes:         0,
				LadderConfig:         testLadderConfig(),
				ShutdownDrainTimeout: 30 * time.Second,
			},
		)
	}
	runnerA := newRunner()
	runnerB := newRunner()
	require.NotEqual(t, runnerA.id, runnerB.id)

	runCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, r := range []*TranscodeRunner{runnerA, runnerB} {
		wg.Add(1)
		go func(r *TranscodeRunner) {
			defer wg.Done()
			r.Run(runCtx)
		}(r)
	}

	require.Eventually(t, func() bool {
		for _, clipID := range clipIDs {
			asset, err := repo.Get(ctx, clipID)
			if err != nil || asset.Status != media.StatusReady {
				return false
			}
		}
		return true
	}, 110*time.Second, 300*time.Millisecond, "every job must reach ready even with two runners racing to claim")

	cancel()
	wg.Wait()

	// Cada job precisa ter sido pego por um único runner: é o que o índice
	// único parcial e o SKIP LOCKED garantem.
	for _, clipID := range clipIDs {
		var lockedBy string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT locked_by FROM transcode_jobs WHERE clip_id = $1 AND status = 'succeeded'`, clipID,
		).Scan(&lockedBy))
		require.Contains(t, []string{runnerA.id, runnerB.id}, lockedBy)
	}
}

// Dois workers processando a mesma fila de exclusão nunca podem pegar a
// mesma linha, e todas precisam ser concluídas.
func TestProcessDeletionQueue_TwoWorkers_ConcurrentClaim_EachPrefixDeletedOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	pool := testutil.NewDB(t)
	blobs, ingestBucket := testutil.NewStorage(t)
	mediaBucket := "test-media-" + uuid.NewString()[:8]
	ctx := context.Background()
	require.NoError(t, blobs.CreateBucketIfNotExists(ctx, mediaBucket))

	repo := media.NewPostgresRepository(pool)
	mediaSvc := media.NewService(repo, blobs, media.ServiceConfig{
		IngestBucket: ingestBucket,
		MediaBucket:  mediaBucket,
	})

	const deletionCount = 50
	prefixes := make([]string, deletionCount)
	for i := range prefixes {
		clipID := testutil.NewClip().Build(t, pool)
		prefix := "clips/" + clipID.String() + "/"
		require.NoError(t, blobs.Put(ctx, mediaBucket, prefix+"marker.txt", bytes.NewReader([]byte("x")), media.PutOptions{}))
		_, err := repo.EnqueueDeletion(ctx, clipID, mediaBucket, prefix)
		require.NoError(t, err)
		prefixes[i] = prefix
	}

	var wg sync.WaitGroup
	results := make(chan struct{ succeeded, failed int }, 2)
	for _, workerID := range []string{"worker-a", "worker-b"} {
		wg.Add(1)
		go func(workerID string) {
			defer wg.Done()
			succeeded, failed, err := mediaSvc.ProcessDeletionQueue(ctx, workerID)
			require.NoError(t, err)
			results <- struct{ succeeded, failed int }{succeeded, failed}
		}(workerID)
	}
	wg.Wait()
	close(results)

	var totalSucceeded int
	for r := range results {
		require.Zero(t, r.failed)
		totalSucceeded += r.succeeded
	}
	require.Equal(t, deletionCount, totalSucceeded, "every due deletion must be claimed and processed by exactly one worker")

	n, err := repo.CountPendingMediaDeletions(ctx)
	require.NoError(t, err)
	require.Zero(t, n)

	for _, prefix := range prefixes {
		objects, err := blobs.List(ctx, mediaBucket, prefix)
		require.NoError(t, err)
		require.Empty(t, objects, "prefix %s must be deleted", prefix)
	}
}
