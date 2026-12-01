package media_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

func TestPostgresRepository_ClaimTranscodeJob_ClaimsQueuedDueJob(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).
		WithStatus("queued").
		WithDurationSeconds(47).
		WithSourceKey("ingest/"+clipID.String()+"/source.mp4").
		Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)

	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)

	require.NoError(t, err)
	require.Equal(t, clipID, job.ClipID)
	require.Equal(t, media.TranscodeJobRunning, job.Status)
	require.Equal(t, "ingest/"+clipID.String()+"/source.mp4", job.SourceKey)
	require.Equal(t, "clips/"+clipID.String()+"/", job.StoragePrefix)
	require.EqualValues(t, 47, job.DeclaredDurationSeconds)
	require.Nil(t, job.TrimStartMs)
	require.Nil(t, job.TrimEndMs)

	var status, lockedBy string
	var leaseExpiresAt time.Time
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, locked_by, lease_expires_at FROM transcode_jobs WHERE id = $1`, job.ID,
	).Scan(&status, &lockedBy, &leaseExpiresAt))
	require.Equal(t, "running", status)
	require.Equal(t, "worker-1", lockedBy)
	require.WithinDuration(t, time.Now().Add(30*time.Minute), leaseExpiresAt, 5*time.Second)

	var assetStatus string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status FROM media_assets WHERE clip_id = $1`, clipID).Scan(&assetStatus))
	require.Equal(t, "transcoding", assetStatus, "Claim must set media_assets to transcoding in the same tx")
}

// O job de um clipe apagado continua na tabela, mas não pode ser pego: o
// worker gastaria tempo com algo que ninguém vai ver e disputaria os
// arquivos com a fila de exclusão.
func TestPostgresRepository_ClaimTranscodeJob_SkipsSoftDeletedClip(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	deleted := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(deleted).WithStatus("queued").WithSourceKey("ingest/"+deleted.String()+"/source.mp4").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id, created_at) VALUES ($1, now() - interval '1 minute')`, deleted)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE clips SET deleted_at = now() WHERE id = $1`, deleted)
	require.NoError(t, err)

	live := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(live).WithStatus("queued").WithSourceKey("ingest/"+live.String()+"/source.mp4").Insert(t, pool)
	_, err = pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, live)
	require.NoError(t, err)

	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)

	require.NoError(t, err)
	require.Equal(t, live, job.ClipID, "the soft-deleted clip's older job must be skipped, not claimed first")

	_, err = repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.ErrorIs(t, err, media.ErrNoTranscodeJobAvailable, "the soft-deleted clip's job must never be claimable")
}

func TestPostgresRepository_ClaimTranscodeJob_NothingQueued_ReturnsErrNoTranscodeJobAvailable(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	_, err := repo.ClaimTranscodeJob(context.Background(), "worker-1", 30*time.Minute)

	require.ErrorIs(t, err, media.ErrNoTranscodeJobAvailable)
}

func TestPostgresRepository_ClaimTranscodeJob_NotYetDue_IsNotClaimable(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `
		INSERT INTO transcode_jobs (clip_id, run_after) VALUES ($1, now() + interval '1 hour')`, clipID)
	require.NoError(t, err)

	_, err = repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)

	require.ErrorIs(t, err, media.ErrNoTranscodeJobAvailable)
}

func TestPostgresRepository_ClaimTranscodeJob_ConcurrentWorkers_EachGetsADifferentJob(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	const n = 5
	clipIDs := make([]uuid.UUID, n)
	for i := range clipIDs {
		clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
		testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
		_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
		require.NoError(t, err)
		clipIDs[i] = clipID
	}

	var mu sync.Mutex
	claimed := map[uuid.UUID]bool{}
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(workerID string) {
			defer wg.Done()
			job, err := repo.ClaimTranscodeJob(ctx, workerID, 30*time.Minute)
			require.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			claimed[job.ClipID] = true
		}("worker-" + uuid.NewString()[:8])
	}
	wg.Wait()

	require.Len(t, claimed, n, "SKIP LOCKED must hand every worker a distinct job, no duplicates")
}

func TestPostgresRepository_HeartbeatTranscodeJob_RenewsLease(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", time.Minute)
	require.NoError(t, err)

	require.NoError(t, repo.HeartbeatTranscodeJob(ctx, job.ID, "worker-1", 30*time.Minute))

	var leaseExpiresAt time.Time
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT lease_expires_at FROM transcode_jobs WHERE id = $1`, job.ID).Scan(&leaseExpiresAt))
	require.WithinDuration(t, time.Now().Add(30*time.Minute), leaseExpiresAt, 5*time.Second)
}

func TestPostgresRepository_HeartbeatTranscodeJob_WrongWorker_ReturnsErrTranscodeJobNotFound(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	err = repo.HeartbeatTranscodeJob(ctx, job.ID, "some-other-worker", 30*time.Minute)

	require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
}

func TestPostgresRepository_RecordTranscodeProgress_UpdatesProgress(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	require.NoError(t, repo.RecordTranscodeProgress(ctx, job.ID, "worker-1", 42))

	var progress int32
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT progress FROM transcode_jobs WHERE id = $1`, job.ID).Scan(&progress))
	require.EqualValues(t, 42, progress)
}

func TestPostgresRepository_CompleteTranscodeJob_PublishesAssetRenditionsAndClip(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	var err error
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err = pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	result := media.TranscodeResult{
		DurationSeconds: 47,
		Width:           1280,
		Height:          720,
		FPS:             30,
		MezzanineKey:    "clips/" + clipID.String() + "/mezzanine.mp4",
		MezzanineBytes:  5_000_000,
		HLSMasterKey:    "clips/" + clipID.String() + "/hls/master.m3u8",
		PosterKey:       "clips/" + clipID.String() + "/poster.jpg",
		TotalBytes:      12_000_000,
		VideoCodec:      media.CodecAV1,
		AudioTrackCount: 2,
		Renditions: []media.RenditionResult{
			{Name: "720p30", Width: 1280, Height: 720, FPS: 30, BandwidthBPS: 3_000_000, PlaylistKey: "clips/" + clipID.String() + "/hls/720p30/index.m3u8", Bytes: 8_000_000},
			{Name: "480p30", Width: 854, Height: 480, FPS: 30, BandwidthBPS: 1_500_000, PlaylistKey: "clips/" + clipID.String() + "/hls/480p30/index.m3u8", Bytes: 4_000_000},
		},
	}

	require.NoError(t, repo.CompleteTranscodeJob(ctx, job.ID, clipID, "worker-1", result))

	var jobStatus string
	var progress int32
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, progress FROM transcode_jobs WHERE id = $1`, job.ID).Scan(&jobStatus, &progress))
	require.Equal(t, "succeeded", jobStatus)
	require.EqualValues(t, 100, progress)

	asset, err := repo.Get(ctx, clipID)
	require.NoError(t, err)
	require.Equal(t, media.StatusReady, asset.Status)
	require.NotNil(t, asset.ReadyAt)
	require.NotNil(t, asset.Width)
	require.EqualValues(t, 1280, *asset.Width)
	require.Len(t, asset.Renditions, 2)
	require.Equal(t, media.CodecAV1, asset.VideoCodec)
	require.EqualValues(t, 2, asset.AudioTrackCount)

	var clipStatus string
	var publishedAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, published_at FROM clips WHERE id = $1`, clipID).Scan(&clipStatus, &publishedAt))
	require.Equal(t, "published", clipStatus)
	require.NotNil(t, publishedAt)

}

func TestPostgresRepository_FailTranscodeJob_BelowLimit_RequeuesWithBackoff(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	terminal, err := repo.FailTranscodeJob(ctx, job.ID, "worker-1", "ffprobe: no video stream")
	require.NoError(t, err)
	require.False(t, terminal, "requeue is not a terminal failure")

	var status string
	var attempts int16
	var runAfter time.Time
	var lastError string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, attempts, run_after, last_error FROM transcode_jobs WHERE id = $1`, job.ID,
	).Scan(&status, &attempts, &runAfter, &lastError))
	require.Equal(t, "queued", status, "below the attempt limit, the job is requeued rather than failed")
	require.EqualValues(t, 1, attempts)
	require.True(t, runAfter.After(time.Now()), "backoff must push run_after into the future")
	require.Equal(t, "ffprobe: no video stream", lastError)

	var assetStatus string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status FROM media_assets WHERE clip_id = $1`, clipID).Scan(&assetStatus))
	require.Equal(t, "queued", assetStatus, "media_assets only moves to failed on the terminal attempt")
}

func TestPostgresRepository_FailTranscodeJob_AtLimit_IsTerminal(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `
		INSERT INTO transcode_jobs (clip_id, attempts) VALUES ($1, 2)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	terminal, err := repo.FailTranscodeJob(ctx, job.ID, "worker-1", "ffmpeg exited with status 1")
	require.NoError(t, err)
	require.True(t, terminal, "the 3rd attempt moves the job to failed")

	var status string
	var attempts int16
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, attempts FROM transcode_jobs WHERE id = $1`, job.ID).Scan(&status, &attempts))
	require.Equal(t, "failed", status)
	require.EqualValues(t, 3, attempts)

	var assetStatus, errorMessage string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, error_message FROM media_assets WHERE clip_id = $1`, clipID,
	).Scan(&assetStatus, &errorMessage))
	require.Equal(t, "failed", assetStatus)
	require.Equal(t, "ffmpeg exited with status 1", errorMessage)

	var clipStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM clips WHERE id = $1`, clipID).Scan(&clipStatus))
	require.Equal(t, "failed", clipStatus, "terminal transcode failure must set clips.status so admin clips.byStatus.failed includes it")
}

// Só o dono de um job em execução pode registrar uma falha nele. Fora isso,
// nada muda, nem na última tentativa, quando a falha também mudaria a mídia
// e o clipe.
func TestPostgresRepository_FailTranscodeJob_NotRunningForWorker_ChangesNothing(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	for _, tc := range []struct {
		name     string
		workerID string
		// arrange muda o job, que worker-1 acabou de reivindicar.
		arrange func(t *testing.T, job media.TranscodeJob)
	}{
		{
			name:     "another worker owns the job",
			workerID: "some-other-worker",
			arrange:  func(*testing.T, media.TranscodeJob) {},
		},
		{
			name:     "the job went back to the queue",
			workerID: "worker-1",
			arrange: func(t *testing.T, job media.TranscodeJob) {
				require.NoError(t, repo.ReleaseTranscodeJob(ctx, job.ID, "worker-1"))
			},
		},
		{
			// Um job concluído mantém o dono, então só o status o protege.
			name:     "the worker already completed the job",
			workerID: "worker-1",
			arrange: func(t *testing.T, job media.TranscodeJob) {
				require.NoError(t, repo.CompleteTranscodeJob(ctx, job.ID, job.ClipID, "worker-1",
					media.TranscodeResult{VideoCodec: media.CodecH264}))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, `TRUNCATE clips CASCADE`)
			require.NoError(t, err)
			clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
			testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
			_, err = pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id, attempts) VALUES ($1, 2)`, clipID)
			require.NoError(t, err)
			job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
			require.NoError(t, err)
			tc.arrange(t, job)

			// Todas as colunas, inclusive updated_at: qualquer UPDATE aparece.
			rows := func() string {
				var rows string
				require.NoError(t, pool.QueryRow(ctx, `
					SELECT jsonb_pretty(jsonb_build_array(to_jsonb(j), to_jsonb(m), to_jsonb(c)))
					FROM transcode_jobs j
					JOIN media_assets m ON m.clip_id = j.clip_id
					JOIN clips c ON c.id = j.clip_id
					WHERE j.id = $1`, job.ID,
				).Scan(&rows))
				return rows
			}
			before := rows()

			terminal, err := repo.FailTranscodeJob(ctx, job.ID, tc.workerID, "ffmpeg exited with status 1")

			require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
			require.False(t, terminal)
			require.Equal(t, before, rows())
		})
	}
}

func TestPostgresRepository_ReleaseTranscodeJob_RequeuesWithoutCountingAnAttempt(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	require.NoError(t, repo.ReleaseTranscodeJob(ctx, job.ID, "worker-1"))

	var status string
	var attempts int16
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, attempts FROM transcode_jobs WHERE id = $1`, job.ID).Scan(&status, &attempts))
	require.Equal(t, "queued", status)
	require.EqualValues(t, 0, attempts, "graceful release is not a failed attempt")

	var assetStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM media_assets WHERE clip_id = $1`, clipID).Scan(&assetStatus))
	require.Equal(t, "queued", assetStatus, "ReleaseTranscodeJob must set media_assets back to queued")

	// O job precisa poder ser pego de novo na hora, então run_after volta
	// para agora.
	reclaimed, err := repo.ClaimTranscodeJob(ctx, "worker-2", 30*time.Minute)
	require.NoError(t, err)
	require.Equal(t, job.ID, reclaimed.ID)
}

// Um worker que já perdeu o job não pode devolver à fila o job de outro.
func TestPostgresRepository_ReleaseTranscodeJob_WrongWorker_ReturnsErrTranscodeJobNotFound(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	err = repo.ReleaseTranscodeJob(ctx, job.ID, "some-other-worker")

	require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE id = $1`, job.ID).Scan(&status))
	require.Equal(t, "running", status, "the real owner's job must be untouched")
}

// Um worker que perdeu o lease não pode sobrescrever o progresso nem o
// resultado do novo dono. O teste seguinte cobre a conclusão do job.
func TestPostgresRepository_RecordTranscodeProgress_WrongWorker_ReturnsErrTranscodeJobNotFound(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	err = repo.RecordTranscodeProgress(ctx, job.ID, "some-other-worker", 99)

	require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
	var progress int32
	require.NoError(t, pool.QueryRow(ctx, `SELECT progress FROM transcode_jobs WHERE id = $1`, job.ID).Scan(&progress))
	require.EqualValues(t, 0, progress, "the real owner's progress must be untouched")
}

func TestPostgresRepository_CompleteTranscodeJob_WrongWorker_ReturnsErrTranscodeJobNotFound(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1)`, clipID)
	require.NoError(t, err)
	job, err := repo.ClaimTranscodeJob(ctx, "worker-1", 30*time.Minute)
	require.NoError(t, err)

	err = repo.CompleteTranscodeJob(ctx, job.ID, clipID, "some-other-worker", media.TranscodeResult{})

	require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE id = $1`, job.ID).Scan(&status))
	require.Equal(t, "running", status, "the real owner's job must be untouched")
	var assetStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM media_assets WHERE clip_id = $1`, clipID).Scan(&assetStatus))
	require.Equal(t, "transcoding", assetStatus, "a stale worker's complete call must not publish over the real owner")
}

func TestPostgresRepository_ReapExpiredTranscodeLeases_RequeuesOnlyExpiredRunningJobs(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	expiredClip := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(expiredClip).WithStatus("transcoding").Insert(t, pool)
	var expiredJobID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO transcode_jobs (clip_id, status, locked_by, lease_expires_at)
		VALUES ($1, 'running', 'dead-worker', now() - interval '1 minute')
		RETURNING id`, expiredClip).Scan(&expiredJobID))

	freshClip := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(freshClip).WithStatus("queued").Insert(t, pool)
	var freshJobID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO transcode_jobs (clip_id, status, locked_by, lease_expires_at)
		VALUES ($1, 'running', 'alive-worker', now() + interval '30 minutes')
		RETURNING id`, freshClip).Scan(&freshJobID))

	reaped, deadLettered, err := repo.ReapExpiredTranscodeLeases(ctx)

	require.NoError(t, err)
	require.Equal(t, 1, reaped)
	require.Equal(t, 0, deadLettered, "a job on its first reap is requeued, not dead-lettered")

	var expiredStatus string
	var expiredAttempts int16
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, attempts FROM transcode_jobs WHERE id = $1`, expiredJobID,
	).Scan(&expiredStatus, &expiredAttempts))
	var freshStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE id = $1`, freshJobID).Scan(&freshStatus))
	require.Equal(t, "queued", expiredStatus)
	require.EqualValues(t, 1, expiredAttempts, "um lease vencido precisa contar como tentativa")
	require.Equal(t, "running", freshStatus, "a lease that hasn't expired must be left alone")

	var expiredAsset string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM media_assets WHERE clip_id = $1`, expiredClip).Scan(&expiredAsset))
	require.Equal(t, "queued", expiredAsset, "Reap must set media_assets back to queued")
}

// Um job que sempre derruba o worker precisa chegar a 'failed', em vez de se
// repetir para sempre. Chegar a 'failed' pelo reaper não apaga o original,
// como em qualquer outra falha definitiva.
func TestPostgresRepository_ReapExpiredTranscodeLeases_ThirdExpiryIsTerminal(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	sourceKey := "ingest/" + clipID.String() + "/source.mp4"
	testutil.NewMedia(clipID).WithStatus("transcoding").WithSourceKey(sourceKey).Insert(t, pool)
	var jobID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO transcode_jobs (clip_id, status, locked_by, lease_expires_at)
		VALUES ($1, 'running', 'dead-worker', now() - interval '1 minute')
		RETURNING id`, clipID).Scan(&jobID))

	// As duas primeiras expirações devolvem o job à fila. Em cada volta, o
	// teste força o lease a vencer, simulando um job que derruba todo worker
	// que o pega.
	for i := 0; i < 2; i++ {
		reaped, deadLettered, err := repo.ReapExpiredTranscodeLeases(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, reaped)
		require.Equal(t, 0, deadLettered)
		_, err = pool.Exec(ctx, `
			UPDATE transcode_jobs SET status = 'running', locked_by = 'dead-worker', lease_expires_at = now() - interval '1 minute'
			WHERE id = $1`, jobID)
		require.NoError(t, err)
	}

	reaped, deadLettered, err := repo.ReapExpiredTranscodeLeases(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, reaped)
	require.Equal(t, 1, deadLettered, "the 3rd reap must be terminal")

	var status string
	var attempts int16
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, attempts FROM transcode_jobs WHERE id = $1`, jobID).Scan(&status, &attempts))
	require.Equal(t, "failed", status)
	require.EqualValues(t, 3, attempts)

	var assetStatus, sourceKeyAfter string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, source_key FROM media_assets WHERE clip_id = $1`, clipID,
	).Scan(&assetStatus, &sourceKeyAfter))
	require.Equal(t, "failed", assetStatus)
	require.Equal(t, sourceKey, sourceKeyAfter,
		"uma falha definitiva pelo reaper não pode limpar source_key")

	var clipStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM clips WHERE id = $1`, clipID).Scan(&clipStatus))
	require.Equal(t, "failed", clipStatus)
}
