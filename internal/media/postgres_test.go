package media_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

func TestPostgresRepository_Get_ReturnsAssetWithRenditions(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	clipID := testutil.NewClip().Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("ready").Insert(t, pool)

	_, err := pool.Exec(context.Background(), `
		UPDATE media_assets
		SET duration_seconds = 47, width = 1920, height = 1080, ready_at = now()
		WHERE clip_id = $1`, clipID)
	require.NoError(t, err)

	_, err = pool.Exec(context.Background(), `
		INSERT INTO media_renditions (clip_id, name, width, height, fps, bandwidth_bps, playlist_key, bytes)
		VALUES
			($1, '1080p60', 1920, 1080, 60, 6000000, 'clips/x/1080p60.m3u8', 45000000),
			($1, '720p60', 1280, 720, 60, 3000000, 'clips/x/720p60.m3u8', 22500000)`,
		clipID)
	require.NoError(t, err)

	a, err := repo.Get(context.Background(), clipID)

	require.NoError(t, err)
	require.Equal(t, clipID, a.ClipID)
	require.Equal(t, media.StatusReady, a.Status)
	require.NotNil(t, a.DurationSeconds)
	require.EqualValues(t, 47, *a.DurationSeconds)
	require.NotNil(t, a.Width)
	require.EqualValues(t, 1920, *a.Width)
	require.NotNil(t, a.ReadyAt)
	require.Len(t, a.Renditions, 2)
	require.Equal(t, "720p60", a.Renditions[0].Name, "ListMediaRenditions orders by bandwidth_bps ascending")
	require.Equal(t, "1080p60", a.Renditions[1].Name)
}

func TestPostgresRepository_Get_UnknownClip_ReturnsErrNotFound(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	_, err := repo.Get(context.Background(), uuid.New())

	require.ErrorIs(t, err, media.ErrNotFound)
}

func TestPostgresRepository_SumReadyBytes_SumsOnlyReadyAssets(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	ready := testutil.NewClip().Build(t, pool)
	testutil.NewMedia(ready).WithStatus("ready").WithTotalBytes(100).Insert(t, pool)

	transcoding := testutil.NewClip().Build(t, pool)
	testutil.NewMedia(transcoding).WithStatus("transcoding").WithTotalBytes(999).Insert(t, pool)

	n, err := repo.SumReadyBytes(context.Background())

	require.NoError(t, err)
	require.EqualValues(t, 100, n)
}

func TestPostgresRepository_SumReadyBytes_ExcludesDeletedClips(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	kept := testutil.NewClip().Build(t, pool)
	testutil.NewMedia(kept).WithStatus("ready").WithTotalBytes(100).Insert(t, pool)

	deleted := testutil.NewClip().Build(t, pool)
	testutil.NewMedia(deleted).WithStatus("ready").WithTotalBytes(500).Insert(t, pool)
	_, err := pool.Exec(context.Background(), `UPDATE clips SET deleted_at = now() WHERE id = $1`, deleted)
	require.NoError(t, err)

	n, err := repo.SumReadyBytes(context.Background())

	require.NoError(t, err)
	require.EqualValues(t, 100, n, "um clipe apagado deixa de contar na hora")
}

func TestPostgresRepository_EnqueueDeletion_ClaimDueDeletions_CompleteDeletion(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	clipID := testutil.NewClip().Build(t, pool)

	d, err := repo.EnqueueDeletion(context.Background(), clipID, "media", "clips/"+clipID.String()+"/")
	require.NoError(t, err)
	require.NotNil(t, d.ClipID)
	require.Equal(t, clipID, *d.ClipID)
	require.EqualValues(t, 0, d.Attempts)

	due, err := repo.ClaimDueDeletions(context.Background(), "worker-1", 5*time.Minute, 10)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, d.ID, due[0].ID)

	var status, lockedBy string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT status, locked_by FROM media_deletions WHERE id = $1`, d.ID,
	).Scan(&status, &lockedBy))
	require.Equal(t, "running", status, "a linha reivindicada precisa passar para running")
	require.Equal(t, "worker-1", lockedBy)

	require.NoError(t, repo.CompleteDeletion(context.Background(), d.ID))

	due, err = repo.ClaimDueDeletions(context.Background(), "worker-1", 5*time.Minute, 10)
	require.NoError(t, err)
	require.Empty(t, due, "a completed deletion's row is gone — its absence is the done state")
}

func TestPostgresRepository_ClaimDueDeletions_ExcludesNotYetDue(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	clipID := testutil.NewClip().Build(t, pool)
	d, err := repo.EnqueueDeletion(context.Background(), clipID, "media", "clips/x/")
	require.NoError(t, err)

	_, err = pool.Exec(context.Background(),
		`UPDATE media_deletions SET run_after = now() + interval '1 hour' WHERE id = $1`, d.ID)
	require.NoError(t, err)

	due, err := repo.ClaimDueDeletions(context.Background(), "worker-1", 5*time.Minute, 10)

	require.NoError(t, err)
	require.Empty(t, due)
}

// Dois workers nunca podem pegar a mesma exclusão.
func TestPostgresRepository_ClaimDueDeletions_AlreadyClaimed_IsNotReclaimable(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	clipID := testutil.NewClip().Build(t, pool)
	_, err := repo.EnqueueDeletion(context.Background(), clipID, "media", "clips/x/")
	require.NoError(t, err)

	first, err := repo.ClaimDueDeletions(context.Background(), "worker-1", 5*time.Minute, 10)
	require.NoError(t, err)
	require.Len(t, first, 1)

	second, err := repo.ClaimDueDeletions(context.Background(), "worker-2", 5*time.Minute, 10)
	require.NoError(t, err)
	require.Empty(t, second, "a running claim must not be handed to a second worker")
}

func TestPostgresRepository_FailDeletion_RequeuesWithBackoffAndRecordsError(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	clipID := testutil.NewClip().Build(t, pool)
	d, err := repo.EnqueueDeletion(context.Background(), clipID, "media", "clips/x/")
	require.NoError(t, err)
	claimed, err := repo.ClaimDueDeletions(context.Background(), "worker-1", 5*time.Minute, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)

	require.NoError(t, repo.FailDeletion(context.Background(), d.ID, "storage unavailable"))

	due, err := repo.ClaimDueDeletions(context.Background(), "worker-1", 5*time.Minute, 10)
	require.NoError(t, err)
	require.Empty(t, due, "backoff pushes run_after into the future — not immediately due again")

	var status string
	var lockedBy *string
	var attempts int16
	var lastError *string
	var runAfter time.Time
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT status, locked_by, attempts, last_error, run_after FROM media_deletions WHERE id = $1`, d.ID,
	).Scan(&status, &lockedBy, &attempts, &lastError, &runAfter))
	require.Equal(t, "queued", status, "FailDeletion precisa liberar a linha")
	require.Nil(t, lockedBy)
	require.EqualValues(t, 1, attempts)
	require.NotNil(t, lastError)
	require.Equal(t, "storage unavailable", *lastError)
	require.True(t, runAfter.After(time.Now()), "never terminal on its own — always requeued for retry")
}

func TestPostgresRepository_FailDeletion_UnknownID_ReturnsErrDeletionNotFound(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	err := repo.FailDeletion(context.Background(), uuid.New(), "boom")

	require.ErrorIs(t, err, media.ErrDeletionNotFound)
}

// Uma exclusão que ficou com um worker que caiu precisa ser recuperada, mas
// uma com lease ainda válido não pode ser alterada.
func TestPostgresRepository_ReapExpiredMediaDeletionLeases_RequeuesOnlyExpiredRunningClaims(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	expiredClip := testutil.NewClip().Build(t, pool)
	var expiredID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO media_deletions (clip_id, bucket, prefix, status, locked_by, lease_expires_at)
		VALUES ($1, 'media', 'clips/x/', 'running', 'dead-worker', now() - interval '1 minute')
		RETURNING id`, expiredClip).Scan(&expiredID))

	freshClip := testutil.NewClip().Build(t, pool)
	var freshID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO media_deletions (clip_id, bucket, prefix, status, locked_by, lease_expires_at)
		VALUES ($1, 'media', 'clips/y/', 'running', 'alive-worker', now() + interval '5 minutes')
		RETURNING id`, freshClip).Scan(&freshID))

	reaped, deadLettered, err := repo.ReapExpiredMediaDeletionLeases(ctx)

	require.NoError(t, err)
	require.Equal(t, 1, reaped)
	require.Equal(t, 0, deadLettered)

	var expiredStatus string
	var expiredLeases, attempts int16
	var runAfter time.Time
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, expired_leases, attempts, run_after FROM media_deletions WHERE id = $1`, expiredID,
	).Scan(&expiredStatus, &expiredLeases, &attempts, &runAfter))
	require.Equal(t, "queued", expiredStatus)
	require.EqualValues(t, 1, expiredLeases)
	require.EqualValues(t, 0, attempts, "um lease vencido não conta como falha comum")
	require.WithinDuration(t, time.Now().Add(time.Minute), runAfter, 5*time.Second)

	var freshStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM media_deletions WHERE id = $1`, freshID).Scan(&freshStatus))
	require.Equal(t, "running", freshStatus, "a lease that hasn't expired must be left alone")
}

// Uma exclusão cujo lease sempre vence precisa chegar a 'failed', em vez de
// se repetir para sempre.
func TestPostgresRepository_ReapExpiredMediaDeletionLeases_ThirdExpiryIsTerminal(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().Build(t, pool)
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO media_deletions (clip_id, bucket, prefix, status, locked_by, lease_expires_at)
		VALUES ($1, 'media', 'clips/x/', 'running', 'dead-worker', now() - interval '1 minute')
		RETURNING id`, clipID).Scan(&id))

	for i := 0; i < 2; i++ {
		reaped, deadLettered, err := repo.ReapExpiredMediaDeletionLeases(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, reaped)
		require.Equal(t, 0, deadLettered)
		_, err = pool.Exec(ctx, `
			UPDATE media_deletions SET status = 'running', locked_by = 'dead-worker', lease_expires_at = now() - interval '1 minute'
			WHERE id = $1`, id)
		require.NoError(t, err)
	}

	reaped, deadLettered, err := repo.ReapExpiredMediaDeletionLeases(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, reaped)
	require.Equal(t, 1, deadLettered, "the 3rd reap must be terminal")

	var status string
	var expiredLeases, attempts int16
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status, expired_leases, attempts FROM media_deletions WHERE id = $1`, id,
	).Scan(&status, &expiredLeases, &attempts))
	require.Equal(t, "failed", status)
	require.EqualValues(t, 3, expiredLeases)
	require.EqualValues(t, 0, attempts)
}

// claimDeletion adianta run_after, para não esperar o intervalo entre as
// tentativas, e reivindica a exclusão. Com leaseDuration negativo, o lease já
// nasce vencido, como se o worker tivesse caído.
func claimDeletion(t *testing.T, pool *pgxpool.Pool, repo *media.PostgresRepository, id uuid.UUID, leaseDuration time.Duration) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `UPDATE media_deletions SET run_after = now() - interval '1 second' WHERE id = $1`, id)
	require.NoError(t, err)
	claimed, err := repo.ClaimDueDeletions(ctx, "worker-1", leaseDuration, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.Equal(t, id, claimed[0].ID)
}

func deletionStatus(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) string {
	t.Helper()
	var status string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT status FROM media_deletions WHERE id = $1`, id).Scan(&status))
	return status
}

// Falhas comuns não contam para o limite de leases vencidos. Com duas falhas
// comuns, o primeiro lease vencido ainda devolve a exclusão à fila.
func TestPostgresRepository_ReapExpiredMediaDeletionLeases_IgnoresOrdinaryFailures(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	d, err := repo.EnqueueDeletion(ctx, uuid.New(), "media", "clips/x/")
	require.NoError(t, err)
	for range 2 {
		claimDeletion(t, pool, repo, d.ID, 5*time.Minute)
		require.NoError(t, repo.FailDeletion(ctx, d.ID, "storage unavailable"))
	}

	claimDeletion(t, pool, repo, d.ID, -time.Minute)
	reaped, deadLettered, err := repo.ReapExpiredMediaDeletionLeases(ctx)

	require.NoError(t, err)
	require.Equal(t, 1, reaped)
	require.Equal(t, 0, deadLettered, "só um lease venceu: a exclusão precisa voltar para a fila")
	require.Equal(t, "queued", deletionStatus(t, pool, d.ID))
	claimDeletion(t, pool, repo, d.ID, 5*time.Minute)
}

// Três leases vencidos passam a exclusão para 'failed', e ela não pode mais
// ser reivindicada.
func TestPostgresRepository_ReapExpiredMediaDeletionLeases_ThreeExpiriesStopTheDeletion(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	d, err := repo.EnqueueDeletion(ctx, uuid.New(), "media", "clips/x/")
	require.NoError(t, err)

	for i := 1; i <= 3; i++ {
		claimDeletion(t, pool, repo, d.ID, -time.Minute)
		reaped, deadLettered, err := repo.ReapExpiredMediaDeletionLeases(ctx)
		require.NoError(t, err)
		require.Equal(t, 1, reaped)
		if i < 3 {
			require.Equal(t, 0, deadLettered, "lease vencido nº %d", i)
			require.Equal(t, "queued", deletionStatus(t, pool, d.ID))
		} else {
			require.Equal(t, 1, deadLettered)
			require.Equal(t, "failed", deletionStatus(t, pool, d.ID))
		}
	}

	_, err = pool.Exec(ctx, `UPDATE media_deletions SET run_after = now() - interval '1 second' WHERE id = $1`, d.ID)
	require.NoError(t, err)
	claimed, err := repo.ClaimDueDeletions(ctx, "worker-1", 5*time.Minute, 10)
	require.NoError(t, err)
	require.Empty(t, claimed)
}

// Uma falha comum nunca é definitiva, nem acima do limite de leases vencidos.
func TestPostgresRepository_FailDeletion_IsNeverTerminal(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	d, err := repo.EnqueueDeletion(ctx, uuid.New(), "media", "clips/x/")
	require.NoError(t, err)

	for range 5 {
		claimDeletion(t, pool, repo, d.ID, 5*time.Minute)
		require.NoError(t, repo.FailDeletion(ctx, d.ID, "storage unavailable"))
		require.Equal(t, "queued", deletionStatus(t, pool, d.ID))
	}

	reaped, deadLettered, err := repo.ReapExpiredMediaDeletionLeases(ctx)
	require.NoError(t, err)
	require.Zero(t, reaped)
	require.Zero(t, deadLettered)
}

func TestPostgresRepository_CountPendingMediaDeletions_CountsQueuedAndRunning(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	clipID := testutil.NewClip().Build(t, pool)
	_, err := repo.EnqueueDeletion(ctx, clipID, "media", "clips/x/")
	require.NoError(t, err)
	claimed, err := repo.ClaimDueDeletions(ctx, "worker-1", 5*time.Minute, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1, "claimed rows (status='running') must still count as pending")

	failedClip := testutil.NewClip().Build(t, pool)
	_, err = pool.Exec(ctx, `
		INSERT INTO media_deletions (clip_id, bucket, prefix, status) VALUES ($1, 'media', 'clips/y/', 'failed')`,
		failedClip)
	require.NoError(t, err)

	n, err := repo.CountPendingMediaDeletions(ctx)

	require.NoError(t, err)
	require.EqualValues(t, 1, n, "a dead-lettered ('failed') row must not count as pending")
}

func TestPostgresRepository_CountQueuedTranscodeJobs(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)

	clipID := testutil.NewClip().Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").WithSourceKey("ingest/"+clipID.String()+"/source.mp4").Insert(t, pool)
	_, err := pool.Exec(context.Background(),
		`INSERT INTO transcode_jobs (clip_id, status) VALUES ($1, 'queued')`, clipID)
	require.NoError(t, err)

	deleted := testutil.NewClip().Build(t, pool)
	testutil.NewMedia(deleted).WithStatus("queued").WithSourceKey("ingest/"+deleted.String()+"/source.mp4").Insert(t, pool)
	_, err = pool.Exec(context.Background(),
		`INSERT INTO transcode_jobs (clip_id, status) VALUES ($1, 'queued')`, deleted)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `UPDATE clips SET deleted_at = now() WHERE id = $1`, deleted)
	require.NoError(t, err)

	n, err := repo.CountQueuedTranscodeJobs(context.Background())

	require.NoError(t, err)
	require.EqualValues(t, 1, n, "queued jobs whose clips are soft-deleted must not count")
}

func TestPostgresRepository_Get_QueuePosition_OldestQueuedIsOne(t *testing.T) {
	pool := testutil.NewDB(t)
	repo := media.NewPostgresRepository(pool)
	ctx := context.Background()

	first := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(first).WithStatus("queued").WithSourceKey("ingest/"+first.String()+"/source.mp4").Insert(t, pool)
	_, err := pool.Exec(ctx, `
		INSERT INTO transcode_jobs (clip_id, status, created_at) VALUES ($1, 'queued', now() - interval '2 minutes')`, first)
	require.NoError(t, err)

	second := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(second).WithStatus("queued").WithSourceKey("ingest/"+second.String()+"/source.mp4").Insert(t, pool)
	_, err = pool.Exec(ctx, `
		INSERT INTO transcode_jobs (clip_id, status, created_at) VALUES ($1, 'queued', now() - interval '1 minute')`, second)
	require.NoError(t, err)

	running := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(running).WithStatus("transcoding").WithSourceKey("ingest/"+running.String()+"/source.mp4").Insert(t, pool)
	_, err = pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id, status) VALUES ($1, 'running')`, running)
	require.NoError(t, err)

	ready := testutil.NewClip().WithStatus("published").Build(t, pool)
	testutil.NewMedia(ready).WithStatus("ready").Insert(t, pool)

	a1, err := repo.Get(ctx, first)
	require.NoError(t, err)
	require.NotNil(t, a1.QueuePosition)
	require.EqualValues(t, 1, *a1.QueuePosition)

	a2, err := repo.Get(ctx, second)
	require.NoError(t, err)
	require.NotNil(t, a2.QueuePosition)
	require.EqualValues(t, 2, *a2.QueuePosition)

	aRun, err := repo.Get(ctx, running)
	require.NoError(t, err)
	require.Nil(t, aRun.QueuePosition, "running jobs are not in the visible queue")

	aReady, err := repo.Get(ctx, ready)
	require.NoError(t, err)
	require.Nil(t, aReady.QueuePosition)
}
