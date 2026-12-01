package media_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
)

// fakeRepo é um media.Repository em memória, controlado pelos campos que
// cada teste define, sem banco.
type fakeRepo struct {
	asset media.Asset
	err   error

	readyBytes           int64
	claimJob             media.TranscodeJob
	claimErr             error
	heartbeatErr         error
	progressErr          error
	completeTranscodeErr error
	failTranscodeErr     error
	failTerminal         bool
	releaseErr           error
	reapCount            int
	reapDeadLettered     int
	reapErr              error

	// Argumentos recebidos, para conferir o que o serviço repassou.
	lastHeartbeatJobID  uuid.UUID
	lastHeartbeatWorker string
	lastProgressJobID   uuid.UUID
	lastProgressWorker  string
	lastProgress        int32
	lastCompleteWorker  string
	lastFailJobID       uuid.UUID
	lastFailWorker      string
	lastFailMessage     string
	lastReleaseJobID    uuid.UUID
	lastReleaseWorker   string

	countQueuedJobs int64
	countQueuedErr  error

	deletions            []media.Deletion
	enqueueErr           error
	claimDeletionsErr    error
	lastClaimWorkerID    string
	completeDeletionErr  error
	failDeletionErr      error
	lastFailDeletionID   uuid.UUID
	lastFailDeletionMsg  string
	reapDeletionsCount   int
	reapDeletionsDead    int
	reapDeletionsErr     error
	pendingDeletionCount int64
	pendingDeletionErr   error
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{}
}

func (f *fakeRepo) Get(context.Context, uuid.UUID) (media.Asset, error) {
	return f.asset, f.err
}

func (f *fakeRepo) SumReadyBytes(context.Context) (int64, error) { return f.readyBytes, nil }

// As transações e o SKIP LOCKED são testados com um Postgres real em
// job_postgres_test.go. Aqui, o teste é como media.Service trata e repassa
// os erros.
func (f *fakeRepo) ClaimTranscodeJob(context.Context, string, time.Duration) (media.TranscodeJob, error) {
	if f.claimErr != nil {
		return media.TranscodeJob{}, f.claimErr
	}
	return f.claimJob, nil
}
func (f *fakeRepo) HeartbeatTranscodeJob(_ context.Context, jobID uuid.UUID, workerID string, _ time.Duration) error {
	f.lastHeartbeatJobID = jobID
	f.lastHeartbeatWorker = workerID
	return f.heartbeatErr
}
func (f *fakeRepo) RecordTranscodeProgress(_ context.Context, jobID uuid.UUID, workerID string, progress int32) error {
	f.lastProgressJobID = jobID
	f.lastProgressWorker = workerID
	f.lastProgress = progress
	return f.progressErr
}
func (f *fakeRepo) CompleteTranscodeJob(_ context.Context, _, _ uuid.UUID, workerID string, _ media.TranscodeResult) error {
	f.lastCompleteWorker = workerID
	return f.completeTranscodeErr
}
func (f *fakeRepo) FailTranscodeJob(_ context.Context, jobID uuid.UUID, workerID, message string) (bool, error) {
	f.lastFailJobID = jobID
	f.lastFailWorker = workerID
	f.lastFailMessage = message
	return f.failTerminal, f.failTranscodeErr
}
func (f *fakeRepo) ReleaseTranscodeJob(_ context.Context, jobID uuid.UUID, workerID string) error {
	f.lastReleaseJobID = jobID
	f.lastReleaseWorker = workerID
	return f.releaseErr
}
func (f *fakeRepo) ReapExpiredTranscodeLeases(context.Context) (int, int, error) {
	return f.reapCount, f.reapDeadLettered, f.reapErr
}

func (f *fakeRepo) CountQueuedTranscodeJobs(context.Context) (int64, error) {
	return f.countQueuedJobs, f.countQueuedErr
}

func (f *fakeRepo) EnqueueDeletion(_ context.Context, clipID uuid.UUID, bucket, prefix string) (media.Deletion, error) {
	if f.enqueueErr != nil {
		return media.Deletion{}, f.enqueueErr
	}
	d := media.Deletion{ID: uuid.New(), ClipID: &clipID, Bucket: bucket, Prefix: prefix}
	f.deletions = append(f.deletions, d)
	return d, nil
}

func (f *fakeRepo) ClaimDueDeletions(_ context.Context, workerID string, _ time.Duration, _ int32) ([]media.Deletion, error) {
	f.lastClaimWorkerID = workerID
	return f.deletions, f.claimDeletionsErr
}

func (f *fakeRepo) CompleteDeletion(_ context.Context, id uuid.UUID) error {
	if f.completeDeletionErr != nil {
		return f.completeDeletionErr
	}
	for i, d := range f.deletions {
		if d.ID == id {
			f.deletions = append(f.deletions[:i], f.deletions[i+1:]...)
			break
		}
	}
	return nil
}

func (f *fakeRepo) FailDeletion(_ context.Context, id uuid.UUID, message string) error {
	f.lastFailDeletionID = id
	f.lastFailDeletionMsg = message
	return f.failDeletionErr
}

func (f *fakeRepo) ReapExpiredMediaDeletionLeases(context.Context) (int, int, error) {
	return f.reapDeletionsCount, f.reapDeletionsDead, f.reapDeletionsErr
}

func (f *fakeRepo) CountPendingMediaDeletions(context.Context) (int64, error) {
	return f.pendingDeletionCount, f.pendingDeletionErr
}

// fakeBlobStore é um media.BlobStore em memória que registra as chamadas.
type fakeBlobStore struct {
	deletedPrefixes []string
	puts            []recordedPut

	listObjects []media.ObjectInfo
	listErr     error
	// deletePrefixErrFor define o erro de cada prefixo, para que só alguns
	// falhem.
	deletePrefixErrFor map[string]error
}

func newFakeBlobStore() *fakeBlobStore {
	return &fakeBlobStore{}
}

// recordedPut guarda os dados de uma chamada a Put.
type recordedPut struct {
	bucket, key, contentType string
	bytes                    []byte
}

func (f *fakeBlobStore) Put(_ context.Context, bucket, key string, r io.Reader, opts media.PutOptions) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.puts = append(f.puts, recordedPut{bucket: bucket, key: key, contentType: opts.ContentType, bytes: b})
	return nil
}
func (f *fakeBlobStore) Get(context.Context, string, string) (io.ReadCloser, error) {
	return nil, media.ErrObjectNotFound
}
func (f *fakeBlobStore) Stat(context.Context, string, string) (media.ObjectInfo, error) {
	return media.ObjectInfo{}, media.ErrObjectNotFound
}
func (f *fakeBlobStore) List(context.Context, string, string) ([]media.ObjectInfo, error) {
	return f.listObjects, f.listErr
}
func (f *fakeBlobStore) DeletePrefix(_ context.Context, _, prefix string) error {
	if err := f.deletePrefixErrFor[prefix]; err != nil {
		return err
	}
	f.deletedPrefixes = append(f.deletedPrefixes, prefix)
	return nil
}
func (f *fakeBlobStore) PublicURL(_, key string) string { return "https://cdn.example/" + key }
func testConfig() media.ServiceConfig {
	return media.ServiceConfig{
		IngestBucket: "ingest",
		MediaBucket:  "media",
	}
}

func TestService_Get_ReturnsAsset(t *testing.T) {
	t.Parallel()

	clipID := uuid.New()
	repo := newFakeRepo()
	repo.asset = media.Asset{ClipID: clipID, Status: media.StatusReady}
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	a, err := svc.Get(context.Background(), clipID)

	require.NoError(t, err)
	require.Equal(t, clipID, a.ClipID)
	require.Equal(t, media.StatusReady, a.Status)
}

func TestService_Get_ResolvesStorageKeysIntoPublicURLs(t *testing.T) {
	t.Parallel()

	clipID := uuid.New()
	master := "clips/" + clipID.String() + "/hls/master.m3u8"
	mezzanine := "clips/" + clipID.String() + "/mezzanine.mp4"
	poster := "clips/" + clipID.String() + "/poster.jpg"
	playlist := "clips/" + clipID.String() + "/hls/720p30/index.m3u8"

	repo := newFakeRepo()
	repo.asset = media.Asset{
		ClipID:       clipID,
		Status:       media.StatusReady,
		HLSMasterKey: &master,
		MezzanineKey: &mezzanine,
		PosterKey:    &poster,
		Renditions:   []media.Rendition{{Name: "720p30", PlaylistKey: playlist}},
	}
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	a, err := svc.Get(context.Background(), clipID)

	require.NoError(t, err)
	require.NotNil(t, a.HLSMasterURL)
	require.Equal(t, "https://cdn.example/"+master, *a.HLSMasterURL)
	require.NotNil(t, a.MezzanineURL)
	require.Equal(t, "https://cdn.example/"+mezzanine, *a.MezzanineURL)
	require.NotNil(t, a.PosterURL)
	require.Equal(t, "https://cdn.example/"+poster, *a.PosterURL)
	require.Len(t, a.Renditions, 1)
	require.Equal(t, "https://cdn.example/"+playlist, a.Renditions[0].PlaylistURL)
}

func TestService_Get_NotYetReady_LeavesURLsNil(t *testing.T) {
	t.Parallel()

	clipID := uuid.New()
	repo := newFakeRepo()
	repo.asset = media.Asset{ClipID: clipID, Status: media.StatusTranscoding}
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	a, err := svc.Get(context.Background(), clipID)

	require.NoError(t, err)
	require.Nil(t, a.HLSMasterURL)
	require.Nil(t, a.MezzanineURL)
	require.Nil(t, a.PosterURL)
}

func TestService_Get_NotFound_PropagatesErrNotFound(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.err = media.ErrNotFound
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	_, err := svc.Get(context.Background(), uuid.New())

	require.ErrorIs(t, err, media.ErrNotFound)
}

func TestService_RecordTranscodeProgress_ErrorPaths(t *testing.T) {
	t.Parallel()

	t.Run("propagates ErrTranscodeJobNotFound", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		repo.progressErr = media.ErrTranscodeJobNotFound
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		err := svc.RecordTranscodeProgress(context.Background(), uuid.New(), "worker-1", 10)

		require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
	})

	t.Run("wraps unexpected errors", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		repo.progressErr = errors.New("db unavailable")
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		err := svc.RecordTranscodeProgress(context.Background(), uuid.New(), "worker-1", 10)

		require.Error(t, err)
		require.NotErrorIs(t, err, media.ErrTranscodeJobNotFound)
	})
}

func TestService_FailTranscodeJob_ErrorPaths(t *testing.T) {
	t.Parallel()

	t.Run("propagates ErrTranscodeJobNotFound", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		repo.failTranscodeErr = media.ErrTranscodeJobNotFound
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		terminal, err := svc.FailTranscodeJob(context.Background(), uuid.New(), "worker-1", "erro")

		require.False(t, terminal)
		require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
	})

	t.Run("wraps unexpected errors", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		repo.failTranscodeErr = errors.New("db unavailable")
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		terminal, err := svc.FailTranscodeJob(context.Background(), uuid.New(), "worker-1", "erro")

		require.False(t, terminal)
		require.Error(t, err)
		require.NotErrorIs(t, err, media.ErrTranscodeJobNotFound)
	})
}

func TestService_ClaimTranscodeJob(t *testing.T) {
	t.Parallel()

	t.Run("returns the claimed job", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		clipID := uuid.New()
		repo.claimJob = media.TranscodeJob{ID: uuid.New(), ClipID: clipID}
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		job, err := svc.ClaimTranscodeJob(context.Background(), "worker-1")

		require.NoError(t, err)
		require.Equal(t, clipID, job.ClipID)
	})

	t.Run("propagates ErrNoTranscodeJobAvailable", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		repo.claimErr = media.ErrNoTranscodeJobAvailable
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		_, err := svc.ClaimTranscodeJob(context.Background(), "worker-1")

		require.ErrorIs(t, err, media.ErrNoTranscodeJobAvailable)
	})

	t.Run("wraps unexpected errors", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		repo.claimErr = errors.New("db unavailable")
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		_, err := svc.ClaimTranscodeJob(context.Background(), "worker-1")

		require.Error(t, err)
		require.NotErrorIs(t, err, media.ErrNoTranscodeJobAvailable)
	})
}

func TestService_HeartbeatTranscodeJob(t *testing.T) {
	t.Parallel()

	jobID := uuid.New()
	repo := newFakeRepo()
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	err := svc.HeartbeatTranscodeJob(context.Background(), jobID, "worker-1")

	require.NoError(t, err)
	require.Equal(t, jobID, repo.lastHeartbeatJobID)
	require.Equal(t, "worker-1", repo.lastHeartbeatWorker)
}

func TestService_HeartbeatTranscodeJob_PropagatesErrTranscodeJobNotFound(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.heartbeatErr = media.ErrTranscodeJobNotFound
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	err := svc.HeartbeatTranscodeJob(context.Background(), uuid.New(), "worker-1")

	require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
}

func TestService_RecordTranscodeProgress(t *testing.T) {
	t.Parallel()

	jobID := uuid.New()
	repo := newFakeRepo()
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	err := svc.RecordTranscodeProgress(context.Background(), jobID, "worker-1", 42)

	require.NoError(t, err)
	require.Equal(t, jobID, repo.lastProgressJobID)
	require.Equal(t, "worker-1", repo.lastProgressWorker)
	require.EqualValues(t, 42, repo.lastProgress)
}

func TestService_CompleteTranscodeJob(t *testing.T) {
	t.Parallel()

	t.Run("succeeds", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		err := svc.CompleteTranscodeJob(context.Background(), uuid.New(), uuid.New(), "worker-1", media.TranscodeResult{})

		require.NoError(t, err)
		require.Equal(t, "worker-1", repo.lastCompleteWorker)
	})

	t.Run("propagates repository error", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		repo.completeTranscodeErr = errors.New("constraint violation")
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		err := svc.CompleteTranscodeJob(context.Background(), uuid.New(), uuid.New(), "worker-1", media.TranscodeResult{})

		require.Error(t, err)
	})

	t.Run("propagates ErrTranscodeJobNotFound", func(t *testing.T) {
		t.Parallel()
		repo := newFakeRepo()
		repo.completeTranscodeErr = media.ErrTranscodeJobNotFound
		svc := media.NewService(repo, newFakeBlobStore(), testConfig())

		err := svc.CompleteTranscodeJob(context.Background(), uuid.New(), uuid.New(), "worker-1", media.TranscodeResult{})

		require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
	})
}

func TestService_FailTranscodeJob(t *testing.T) {
	t.Parallel()

	jobID := uuid.New()
	repo := newFakeRepo()
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	terminal, err := svc.FailTranscodeJob(context.Background(), jobID, "worker-1", "este arquivo não tem vídeo")

	require.NoError(t, err)
	require.False(t, terminal)
	require.Equal(t, jobID, repo.lastFailJobID)
	require.Equal(t, "worker-1", repo.lastFailWorker)
	require.Equal(t, "este arquivo não tem vídeo", repo.lastFailMessage)
}

func TestService_FailTranscodeJob_PropagatesTerminal(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.failTerminal = true
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	terminal, err := svc.FailTranscodeJob(context.Background(), uuid.New(), "worker-1", "ffmpeg exited with status 1")

	require.NoError(t, err)
	require.True(t, terminal)
}

func TestService_ReleaseTranscodeJob(t *testing.T) {
	t.Parallel()

	jobID := uuid.New()
	repo := newFakeRepo()
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	err := svc.ReleaseTranscodeJob(context.Background(), jobID, "worker-1")

	require.NoError(t, err)
	require.Equal(t, jobID, repo.lastReleaseJobID)
	require.Equal(t, "worker-1", repo.lastReleaseWorker)
}

func TestService_ReleaseTranscodeJob_PropagatesErrTranscodeJobNotFound(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.releaseErr = media.ErrTranscodeJobNotFound
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	err := svc.ReleaseTranscodeJob(context.Background(), uuid.New(), "worker-1")

	require.ErrorIs(t, err, media.ErrTranscodeJobNotFound)
}

func TestService_ReapExpiredTranscodeLeases(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.reapCount = 3
	repo.reapDeadLettered = 1
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	reaped, deadLettered, err := svc.ReapExpiredTranscodeLeases(context.Background())

	require.NoError(t, err)
	require.Equal(t, 3, reaped)
	require.Equal(t, 1, deadLettered)
}

func TestService_EnqueueDeletion(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())
	clipID := uuid.New()

	err := svc.EnqueueDeletion(context.Background(), clipID)

	require.NoError(t, err)
	require.Len(t, repo.deletions, 1)
	require.Equal(t, clipID, *repo.deletions[0].ClipID)
	require.Equal(t, "media", repo.deletions[0].Bucket)
	require.Equal(t, "clips/"+clipID.String()+"/", repo.deletions[0].Prefix)
}

// O original de um clipe que não chegou a `ready` também precisa ser
// removido, porque nada mais o apagaria.
func TestService_EnqueueDeletion_PendingAssetAlsoEnqueuesIngestDeletion(t *testing.T) {
	t.Parallel()

	for _, status := range []media.Status{media.StatusQueued, media.StatusTranscoding, media.StatusFailed} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()

			repo := newFakeRepo()
			sessionID := uuid.New().String()
			sourceKey := "ingest/" + sessionID + "/source.mp4"
			repo.asset = media.Asset{Status: status, SourceKey: &sourceKey}
			svc := media.NewService(repo, newFakeBlobStore(), testConfig())
			clipID := uuid.New()

			err := svc.EnqueueDeletion(context.Background(), clipID)

			require.NoError(t, err)
			require.Len(t, repo.deletions, 2)
			require.Equal(t, "media", repo.deletions[0].Bucket)
			require.Equal(t, "clips/"+clipID.String()+"/", repo.deletions[0].Prefix)
			require.Equal(t, "ingest", repo.deletions[1].Bucket)
			require.Equal(t, "ingest/"+sessionID+"/", repo.deletions[1].Prefix)
		})
	}
}

// Numa mídia `ready`, source_key continua preenchida, mas o worker já apagou
// o original. Agendar outra remoção seria desnecessário.
func TestService_EnqueueDeletion_ReadyAssetSkipsIngestDeletion(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	sourceKey := "ingest/" + uuid.New().String() + "/source.mp4"
	repo.asset = media.Asset{Status: media.StatusReady, SourceKey: &sourceKey}
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())
	clipID := uuid.New()

	err := svc.EnqueueDeletion(context.Background(), clipID)

	require.NoError(t, err)
	require.Len(t, repo.deletions, 1, "a ready asset's already-deleted ingest object must not be re-enqueued")
}

func TestService_ProcessDeletionQueue_SucceedsAndCompletesRow(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.deletions = []media.Deletion{{ID: uuid.New(), Bucket: "media", Prefix: "clips/a/"}}
	blobs := newFakeBlobStore()
	svc := media.NewService(repo, blobs, testConfig())

	succeeded, failed, err := svc.ProcessDeletionQueue(context.Background(), "worker-1")

	require.NoError(t, err)
	require.Equal(t, 1, succeeded)
	require.Equal(t, 0, failed)
	require.Empty(t, repo.deletions)
	require.Contains(t, blobs.deletedPrefixes, "clips/a/")
	require.Equal(t, "worker-1", repo.lastClaimWorkerID)
}

func TestService_ProcessDeletionQueue_FailureRequeuesWithoutCrashingSweep(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	failing := uuid.New()
	repo.deletions = []media.Deletion{
		{ID: failing, Bucket: "media", Prefix: "clips/broken/"},
		{ID: uuid.New(), Bucket: "media", Prefix: "clips/ok/"},
	}
	blobs := newFakeBlobStore()
	blobs.deletePrefixErrFor = map[string]error{"clips/broken/": errors.New("storage unavailable")}
	svc := media.NewService(repo, blobs, testConfig())

	succeeded, failed, err := svc.ProcessDeletionQueue(context.Background(), "worker-1")

	require.NoError(t, err)
	require.Equal(t, 1, succeeded)
	require.Equal(t, 1, failed)
	require.Equal(t, failing, repo.lastFailDeletionID)
	require.Contains(t, blobs.deletedPrefixes, "clips/ok/")
	require.NotContains(t, blobs.deletedPrefixes, "clips/broken/")
}

func TestService_ProcessDeletionQueue_PropagatesClaimError(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.claimDeletionsErr = errors.New("db unavailable")
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	_, _, err := svc.ProcessDeletionQueue(context.Background(), "worker-1")

	require.Error(t, err)
}

func TestService_ReapExpiredMediaDeletionLeases(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.reapDeletionsCount = 2
	repo.reapDeletionsDead = 1
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	reaped, deadLettered, err := svc.ReapExpiredMediaDeletionLeases(context.Background())

	require.NoError(t, err)
	require.Equal(t, 2, reaped)
	require.Equal(t, 1, deadLettered)
}

func TestService_ReapExpiredMediaDeletionLeases_PropagatesError(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.reapDeletionsErr = errors.New("db unavailable")
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	_, _, err := svc.ReapExpiredMediaDeletionLeases(context.Background())

	require.Error(t, err)
}

func TestService_MediaDeletionQueueDepth(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.pendingDeletionCount = 7
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	n, err := svc.MediaDeletionQueueDepth(context.Background())

	require.NoError(t, err)
	require.Equal(t, int64(7), n)
}

func TestService_GlobalStorageUsage(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.readyBytes = 42
	cfg := testConfig()
	svc := media.NewService(repo, newFakeBlobStore(), cfg)

	used, err := svc.GlobalStorageUsage(context.Background())

	require.NoError(t, err)
	require.Equal(t, int64(42), used)
	_ = cfg
}

func TestService_TranscodeQueueDepth(t *testing.T) {
	t.Parallel()

	repo := newFakeRepo()
	repo.countQueuedJobs = 5
	svc := media.NewService(repo, newFakeBlobStore(), testConfig())

	n, err := svc.TranscodeQueueDepth(context.Background())

	require.NoError(t, err)
	require.Equal(t, int64(5), n)
}
