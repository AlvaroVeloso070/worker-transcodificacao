package main

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

// Um job ainda em andamento depois de shutdownDrainTimeout precisa ser
// interrompido e voltar para a fila, sem contar uma tentativa. O ctx é
// cancelado assim que o job passa para 'running', e o limite é bem menor que
// uma codificação real, então ele sempre vence no meio do processamento.
func TestTranscodeRunner_ShutdownDrain_JobReleasedAfterDrainTimeoutExpires(t *testing.T) {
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

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	sourceKey := "ingest/" + clipID.String() + "/source.mp4"
	testutil.NewMedia(clipID).
		WithStatus("queued").
		WithDurationSeconds(5).
		WithSourceKey(sourceKey).
		Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)

	sourceBytes, err := os.ReadFile(fixtureMP4)
	require.NoError(t, err)
	require.NoError(t, blobs.Put(ctx, ingestBucket, sourceKey, bytes.NewReader(sourceBytes), media.PutOptions{}))

	scratchDir := t.TempDir()
	runner := NewTranscodeRunner(
		pool, mediaSvc, blobs,
		transcode.NewProber(testFFprobePath()),
		transcode.NewEncoder(testFFmpegPath()),
		TranscodeRunnerConfig{
			IngestBucket:         ingestBucket,
			MediaBucket:          mediaBucket,
			ScratchDir:           scratchDir,
			Concurrency:          1,
			MinFreeBytes:         0,
			LadderConfig:         testLadderConfig(),
			ShutdownDrainTimeout: 50 * time.Millisecond, // bem menor que uma codificação real
		},
	)

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()

	require.Eventually(t, func() bool {
		var status string
		err := pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE clip_id = $1`, clipID).Scan(&status)
		return err == nil && status == "running"
	}, 10*time.Second, 20*time.Millisecond, "job never reached transcode_jobs.status='running'")

	// Equivale ao SIGTERM: o worker para de pegar jobs na hora, e o job em
	// andamento tem até shutdownDrainTimeout para terminar.
	cancel()

	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("runner.Run never returned after ctx was canceled and the drain timeout expired")
	}

	var jobStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE clip_id = $1`, clipID).Scan(&jobStatus))
	require.Equal(t, "queued", jobStatus,
		"a job that didn't finish within the drain timeout must be released back to the queue, not left running or marked failed")

	asset, err := repo.Get(ctx, clipID)
	require.NoError(t, err)
	require.Equal(t, media.StatusQueued, asset.Status)

	// O diretório temporário precisa ser removido mesmo quando o job é
	// interrompido.
	entries, err := os.ReadDir(scratchDir)
	require.NoError(t, err)
	require.Empty(t, entries, "shutdown drain must not leave an orphaned scratch directory")
}
