package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/metrics"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

const fixtureMP4 = "../../internal/platform/transcode/testdata/sample.mp4" // 5s, 1280x720, 30 fps

func testFFmpegPath() string {
	if p := os.Getenv("WORKER_TEST_FFMPEG_PATH"); p != "" {
		return p
	}
	return "ffmpeg"
}

func testFFprobePath() string {
	if p := os.Getenv("WORKER_TEST_FFPROBE_PATH"); p != "" {
		return p
	}
	return "ffprobe"
}

// testLadderConfig permite reduzir a qualidade para os testes rodarem mais
// rápido (WORKER_TEST_LADDER_{1080,720,480}P_BPS). Sem essas variáveis, usa
// os bitrates de produção. O codec é sempre H.264; os testes de AV1 ficam em
// platform/transcode.
func testLadderConfig() media.LadderConfig {
	defaults := media.DefaultLadderBitrates(media.CodecH264)
	return media.LadderConfig{
		Codec: media.CodecH264,
		Bitrates: media.LadderBitrates{
			P1080BPS: testBitrateEnv("WORKER_TEST_LADDER_1080P_BPS", defaults.P1080BPS),
			P720BPS:  testBitrateEnv("WORKER_TEST_LADDER_720P_BPS", defaults.P720BPS),
			P480BPS:  testBitrateEnv("WORKER_TEST_LADDER_480P_BPS", defaults.P480BPS),
		},
	}
}

func testBitrateEnv(name string, def int64) int64 {
	val := os.Getenv(name)
	if val == "" {
		return def
	}
	n, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func TestTranscodeRunner_ProcessesAJobEndToEnd(t *testing.T) {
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
			MinFreeBytes:         0, // sem mínimo de espaço livre
			LadderConfig:         testLadderConfig(),
			ShutdownDrainTimeout: 30 * time.Second,
		},
	)

	jobsBefore := transcodeJobsCount("success")

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()

	require.Eventually(t, func() bool {
		asset, err := repo.Get(ctx, clipID)
		return err == nil && asset.Status == media.StatusReady
	}, 45*time.Second, 200*time.Millisecond, "transcode job never reached media_assets.status='ready'")

	cancel()
	<-done

	asset, err := repo.Get(ctx, clipID)
	require.NoError(t, err)
	require.Equal(t, media.StatusReady, asset.Status)
	require.NotNil(t, asset.ReadyAt)
	require.NotEmpty(t, asset.Renditions)

	// Um job concluído registra a duração e conta em
	// worker_transcode_jobs_total{outcome="success"}.
	require.Equal(t, jobsBefore+1, transcodeJobsCount("success"))

	var clipStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM clips WHERE id = $1`, clipID).Scan(&clipStatus))
	require.Equal(t, "published", clipStatus)

	// As playlists, o mezanino e a capa precisam estar no bucket de mídia.
	objects, err := blobs.List(ctx, mediaBucket, "clips/"+clipID.String()+"/")
	require.NoError(t, err)
	require.NotEmpty(t, objects)
	audioPrefix := "clips/" + clipID.String() + "/hls/audio/"
	var hasMaster, hasMezzanine, hasPoster, hasAudioPlaylist bool
	var audioSegments int
	for _, obj := range objects {
		switch {
		case obj.Key == "clips/"+clipID.String()+"/hls/master.m3u8":
			hasMaster = true
		case obj.Key == "clips/"+clipID.String()+"/mezzanine.mp4":
			hasMezzanine = true
		case obj.Key == "clips/"+clipID.String()+"/poster.jpg":
			hasPoster = true
		case obj.Key == audioPrefix+"index.m3u8":
			hasAudioPlaylist = true
		case strings.HasPrefix(obj.Key, audioPrefix):
			audioSegments++ // arquivo de inicialização e segmentos, com os nomes dados pelo ffmpeg
		}
	}
	require.True(t, hasMaster, "master.m3u8 must be published")
	require.True(t, hasMezzanine, "mezzanine.mp4 must be published")
	require.True(t, hasPoster, "poster.jpg must be published")
	// O grupo de áudio compartilhado (hls/audio/) não aparece em Renditions,
	// então seria fácil deixar de publicá-lo sem perceber.
	require.True(t, hasAudioPlaylist, "hls/audio/index.m3u8 must be published")
	require.Positive(t, audioSegments, "hls/audio/ must publish its init and media segments, not just the playlist")

	// Depois do sucesso, o original sempre é apagado.
	ingestObjects, err := blobs.List(ctx, ingestBucket, "ingest/"+clipID.String()+"/")
	require.NoError(t, err)
	require.Empty(t, ingestObjects, "the raw ingest object must be gone once the job succeeds")
}

func TestTranscodeRunner_ResumesAJobAbandonedByAnotherWorker(t *testing.T) {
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
		WithStatus("transcoding").
		WithDurationSeconds(5).
		WithSourceKey(sourceKey).
		Insert(t, pool)

	// Simula um worker que pegou o job, começou a processá-lo e sumiu antes
	// de renovar o lease.
	_, err := pool.Exec(ctx, `
		INSERT INTO transcode_jobs (clip_id, status, locked_by, lease_expires_at)
		VALUES ($1, 'running', 'dead-worker', now() - interval '1 minute')`, clipID)
	require.NoError(t, err)

	sourceBytes, err := os.ReadFile(fixtureMP4)
	require.NoError(t, err)
	require.NoError(t, blobs.Put(ctx, ingestBucket, sourceKey, bytes.NewReader(sourceBytes), media.PutOptions{}))

	reaped, deadLettered, err := mediaSvc.ReapExpiredTranscodeLeases(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, reaped)
	require.Equal(t, 0, deadLettered)

	// Um job recuperado pelo reaper espera como qualquer outra falha
	// (nextRunAfter), cerca de 60s. Este teste só verifica se outro worker
	// retoma o job, então adianta run_after para agora.
	_, err = pool.Exec(ctx, `UPDATE transcode_jobs SET run_after = now() WHERE clip_id = $1`, clipID)
	require.NoError(t, err)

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
			ShutdownDrainTimeout: 30 * time.Second,
		},
	)

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()

	require.Eventually(t, func() bool {
		asset, err := repo.Get(ctx, clipID)
		return err == nil && asset.Status == media.StatusReady
	}, 45*time.Second, 200*time.Millisecond, "a different worker must pick up and finish the reaped job")

	cancel()
	<-done
}

// prefixDeleteRecorder registra os prefixos recebidos por DeletePrefix, para
// mostrar que failJob nunca apaga o original.
type prefixDeleteRecorder struct {
	media.BlobStore
	mu       sync.Mutex
	prefixes []string
}

func (r *prefixDeleteRecorder) DeletePrefix(ctx context.Context, bucket, prefix string) error {
	r.mu.Lock()
	r.prefixes = append(r.prefixes, prefix)
	r.mu.Unlock()
	if r.BlobStore == nil {
		return nil
	}
	return r.BlobStore.DeletePrefix(ctx, bucket, prefix)
}

func (r *prefixDeleteRecorder) deleted(prefix string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.prefixes {
		if p == prefix {
			return true
		}
	}
	return false
}

func (r *prefixDeleteRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.prefixes))
	copy(out, r.prefixes)
	return out
}

func transcodeFailureCount(reason string) float64 {
	req := httptest.NewRequest("GET", "/metrics", nil)
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, req)
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		return 0
	}
	needle := `worker_transcode_failures_total{reason="` + reason + `"}`
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.HasPrefix(line, needle) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		v, _ := strconv.ParseFloat(fields[len(fields)-1], 64)
		return v
	}
	return 0
}

func transcodeJobsCount(outcome string) float64 {
	req := httptest.NewRequest("GET", "/metrics", nil)
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, req)
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		return 0
	}
	needle := `worker_transcode_jobs_total{outcome="` + outcome + `"}`
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.HasPrefix(line, needle) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		v, _ := strconv.ParseFloat(fields[len(fields)-1], 64)
		return v
	}
	return 0
}

func TestTranscodeRunner_UnprocessableProbe_DoesNotDeleteIngest(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	pool := testutil.NewDB(t)
	blobs, ingestBucket := testutil.NewStorage(t)
	recorder := &prefixDeleteRecorder{BlobStore: blobs}
	mediaBucket := "test-media-" + uuid.NewString()[:8]
	ctx := context.Background()
	require.NoError(t, blobs.CreateBucketIfNotExists(ctx, mediaBucket))

	repo := media.NewPostgresRepository(pool)
	mediaSvc := media.NewService(repo, recorder, media.ServiceConfig{
		IngestBucket:           ingestBucket,
		MediaBucket:            mediaBucket,
		TranscodeLeaseDuration: 30 * time.Minute,
	})

	// sample.mp4 tem 5s. Declarar 180s faz a comparação de duração falhar
	// depois da análise do arquivo. Com attempts=2, esta já é a terceira
	// tentativa, então a falha é definitiva, sem precisar esperar.
	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	sourceKey := "ingest/" + clipID.String() + "/source.mp4"
	ingestPrefix := "ingest/" + clipID.String() + "/"
	testutil.NewMedia(clipID).
		WithStatus("queued").
		WithDurationSeconds(180).
		WithSourceKey(sourceKey).
		Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id, attempts) VALUES ($1, 2)`, clipID)
	require.NoError(t, err)

	sourceBytes, err := os.ReadFile(fixtureMP4)
	require.NoError(t, err)
	require.NoError(t, blobs.Put(ctx, ingestBucket, sourceKey, bytes.NewReader(sourceBytes), media.PutOptions{}))

	scratchDir := t.TempDir()
	runner := NewTranscodeRunner(
		pool, mediaSvc, recorder,
		transcode.NewProber(testFFprobePath()),
		transcode.NewEncoder(testFFmpegPath()),
		TranscodeRunnerConfig{
			IngestBucket:         ingestBucket,
			MediaBucket:          mediaBucket,
			ScratchDir:           scratchDir,
			Concurrency:          1,
			MinFreeBytes:         0,
			LadderConfig:         testLadderConfig(),
			ShutdownDrainTimeout: 30 * time.Second,
		},
	)

	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()

	require.Eventually(t, func() bool {
		var status string
		err := pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE clip_id = $1`, clipID).Scan(&status)
		return err == nil && status == "failed"
	}, 15*time.Second, 100*time.Millisecond, "unprocessable probe must fail the job terminally")

	cancel()
	<-done

	require.False(t, recorder.deleted(ingestPrefix), "failJob must not DeletePrefix ingest; RetryTranscode reuses source_key")
	ingestObjects, err := blobs.List(ctx, ingestBucket, ingestPrefix)
	require.NoError(t, err)
	require.NotEmpty(t, ingestObjects, "the raw ingest object must survive a terminal transcode failure so a later claim can GetObject")
}

// O original é uma playlist HLS cujo único segmento é outro mp4 válido no
// disco do worker, com a duração declarada correta. Sem
// CheckSourceContainer, o ffmpeg leria esse outro arquivo.
func TestTranscodeRunner_HLSPlaylistSource_IsRejectedBeforeEncoding(t *testing.T) {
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
	sourceKey := "ingest/" + clipID.String() + "/source.m3u8"
	testutil.NewMedia(clipID).
		WithStatus("queued").
		WithDurationSeconds(5).
		WithSourceKey(sourceKey).
		Insert(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO transcode_jobs (clip_id, attempts) VALUES ($1, 2)`, clipID)
	require.NoError(t, err)

	// O job falharia mesmo sem a verificação, mas só depois de ler o outro
	// arquivo, ao extrair a capa. Por isso o teste confere o motivo da
	// falha, e não só que ela aconteceu.
	logs := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	elsewhere, err := filepath.Abs(fixtureMP4)
	require.NoError(t, err)
	playlist := "#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXTINF:5,\n" + elsewhere + "\n#EXT-X-ENDLIST\n"
	require.NoError(t, blobs.Put(ctx, ingestBucket, sourceKey, strings.NewReader(playlist), media.PutOptions{}))

	runner := NewTranscodeRunner(
		pool, mediaSvc, blobs,
		transcode.NewProber(testFFprobePath()),
		transcode.NewEncoder(testFFmpegPath()),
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

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		runner.Run(runCtx)
		close(done)
	}()

	require.Eventually(t, func() bool {
		var status string
		err := pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE clip_id = $1`, clipID).Scan(&status)
		return err == nil && (status == "failed" || status == "succeeded")
	}, 45*time.Second, 100*time.Millisecond)

	cancel()
	<-done

	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE clip_id = $1`, clipID).Scan(&status))
	require.Equal(t, "failed", status, "an HLS source must never be encoded")
	published, err := blobs.List(ctx, mediaBucket, "clips/"+clipID.String()+"/")
	require.NoError(t, err)
	require.Empty(t, published, "nothing may be published from a rejected source")
	require.Contains(t, logs.String(), "container do original recusado")
	require.NotContains(t, logs.String(), "msg=encode", "no ffmpeg command may read a rejected source")
}

// lockedBuffer é um bytes.Buffer que pode ser usado ao mesmo tempo pelas
// goroutines do runner, que escrevem o log, e pelo teste, que o lê.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestTranscodeRunner_FailJob_DoesNotDeleteIngestAndCountsOnlyTerminal(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	pool := testutil.NewDB(t)
	ctx := context.Background()
	spy := &prefixDeleteRecorder{}
	mediaSvc := media.NewService(media.NewPostgresRepository(pool), spy, media.ServiceConfig{
		TranscodeLeaseDuration: 30 * time.Minute,
	})

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("queued").Insert(t, pool)
	var jobID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO transcode_jobs (clip_id) VALUES ($1) RETURNING id`, clipID).Scan(&jobID))

	runner := NewTranscodeRunner(
		pool, mediaSvc, spy,
		nil, nil,
		TranscodeRunnerConfig{
			IngestBucket:         "ingest",
			MediaBucket:          "media",
			ScratchDir:           t.TempDir(),
			Concurrency:          1,
			MinFreeBytes:         0,
			LadderConfig:         testLadderConfig(),
			ShutdownDrainTimeout: 30 * time.Second,
		},
	)

	reason := "fail-job-metric-" + jobID.String()
	require.Zero(t, transcodeFailureCount(reason))
	before := transcodeJobsCount("failure")

	runner.failJob(ctx, jobID, reason)
	runner.failJob(ctx, jobID, reason)

	require.Empty(t, spy.recorded(), "failJob must never DeletePrefix, including on non-terminal requeue")
	require.Zero(t, transcodeFailureCount(reason), "TranscodeFailuresTotal must not increment on attempt 1 or 2")
	require.Equal(t, before, transcodeJobsCount("failure"),
		"TranscodeJobsTotal must not increment on attempt 1 or 2 either")

	var status string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE id = $1`, jobID).Scan(&status))
	require.Equal(t, "queued", status)

	runner.failJob(ctx, jobID, reason)

	require.Empty(t, spy.recorded(), "failJob must not DeletePrefix ingest on the terminal attempt either")
	require.Equal(t, 1.0, transcodeFailureCount(reason),
		"TranscodeFailuresTotal increments only on the 3rd, terminal failure")
	require.Equal(t, before+1, transcodeJobsCount("failure"),
		"TranscodeJobsTotal{pipeline=client,outcome=failure} increments only on the 3rd, terminal failure")
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM transcode_jobs WHERE id = $1`, jobID).Scan(&status))
	require.Equal(t, "failed", status)
}

// Se o heartbeat falhar, jobCtx precisa ser cancelado com errHeartbeatLost,
// a causa que processJob usa para abandonar o job. Como locked_by nunca é o
// id deste runner, o primeiro heartbeat já falha, e o teste não precisa
// executar o ffmpeg.
func TestTranscodeRunner_HeartbeatLoop_CancelsJobContextOnLeaseLoss(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	pool := testutil.NewDB(t)
	ctx := context.Background()
	mediaSvc := media.NewService(media.NewPostgresRepository(pool), nil, media.ServiceConfig{
		TranscodeLeaseDuration: 30 * time.Minute,
	})

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	testutil.NewMedia(clipID).WithStatus("transcoding").Insert(t, pool)
	var jobID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO transcode_jobs (clip_id, status, locked_by, lease_expires_at)
		VALUES ($1, 'running', 'some-other-worker', now() + interval '30 minutes')
		RETURNING id`, clipID).Scan(&jobID))

	runner := NewTranscodeRunner(
		pool, mediaSvc, nil,
		nil, nil,
		TranscodeRunnerConfig{
			IngestBucket:         "ingest",
			MediaBucket:          "media",
			ScratchDir:           t.TempDir(),
			Concurrency:          1,
			MinFreeBytes:         0,
			LadderConfig:         testLadderConfig(),
			ShutdownDrainTimeout: 30 * time.Second,
		},
	)
	runner.heartbeatInterval = 20 * time.Millisecond // runner.id nunca será 'some-other-worker'

	jobCtx, cancelJob := context.WithCancelCause(ctx)
	heartbeatCtx, stopHeartbeat := context.WithCancel(ctx)
	defer stopHeartbeat()

	go runner.heartbeatLoop(heartbeatCtx, jobID, slog.Default(), cancelJob)

	select {
	case <-jobCtx.Done():
		require.ErrorIs(t, context.Cause(jobCtx), errHeartbeatLost)
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeatLoop never canceled jobCtx after failing to renew a lease it doesn't hold")
	}
}

// No fim do job, mesmo depois de um panic, as goroutines do heartbeat e do
// desligamento também terminam. Sem isso, as duas continuariam rodando
// depois de cada job, e o heartbeat tentaria renovar um lease que já acabou.
func TestProcessJob_StopsItsGoroutines(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	// waitRunning espera cada uma das duas goroutines aparecer want vezes.
	waitRunning := func(t *testing.T, want int) {
		t.Helper()
		require.Eventually(t, func() bool {
			stacks := make([]byte, 1<<20)
			stacks = stacks[:runtime.Stack(stacks, true)]
			return bytes.Count(stacks, []byte("(*TranscodeRunner).heartbeatLoop(")) == want &&
				bytes.Count(stacks, []byte("(*TranscodeRunner).shutdownWatcher(")) == want
		}, 5*time.Second, 10*time.Millisecond, "want %d of each goroutine", want)
	}

	for _, panics := range []bool{false, true} {
		t.Run("panic="+strconv.FormatBool(panics), func(t *testing.T) {
			h := newJobHarness(t, pool, jobSeed{})
			h.store.onOp = func(op string) error {
				if strings.HasPrefix(op, "GET ") {
					waitRunning(t, 1)
					if panics {
						panic("storage com defeito")
					}
				}
				return nil
			}

			h.run()

			waitRunning(t, 0)
		})
	}
}

// O desligamento (ctx cancelado) sempre tem prioridade sobre a perda do
// lease (jobCtx cancelado), e um não implica o outro.
func TestClassifyJobInterruption(t *testing.T) {
	t.Run("outer ctx canceled means graceful shutdown, even if jobCtx also lost its lease", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		jobCtx, cancelJob := context.WithCancelCause(context.Background())
		cancelJob(errHeartbeatLost)

		require.Equal(t, jobOutcomeReleased, classifyJobInterruption(ctx, jobCtx))
	})

	t.Run("jobCtx canceled with errHeartbeatLost and outer ctx alive means abandoned", func(t *testing.T) {
		ctx := context.Background()
		jobCtx, cancelJob := context.WithCancelCause(context.Background())
		cancelJob(errHeartbeatLost)

		require.Equal(t, jobOutcomeAbandoned, classifyJobInterruption(ctx, jobCtx))
	})

	t.Run("neither ctx interrupted means a real processing failure", func(t *testing.T) {
		ctx := context.Background()
		jobCtx := context.Background()

		require.Equal(t, jobOutcomeFailed, classifyJobInterruption(ctx, jobCtx))
	})
}

func TestIngestPrefixFromSourceKey(t *testing.T) {
	sessionID := "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
	require.Equal(t, "ingest/"+sessionID+"/", ingestPrefixFromSourceKey("ingest/"+sessionID+"/source.mp4"))
	require.Equal(t, "ingest/"+sessionID+"/", ingestPrefixFromSourceKey("ingest/"+sessionID+"/source.mkv"))
	require.Empty(t, ingestPrefixFromSourceKey(""))
	require.Empty(t, ingestPrefixFromSourceKey("source.mp4"))
	require.Empty(t, ingestPrefixFromSourceKey("ingest/source.mp4"), "never delete the whole ingest/ prefix")
	require.Empty(t, ingestPrefixFromSourceKey("clips/x/poster.jpg"))
}

// O domínio precisa dar o mesmo resultado para os mesmos casos. Veja
// TestIngestPrefixFromSourceKey_SharedCases em internal/media.
func TestIngestPrefixFromSourceKey_SharedCases(t *testing.T) {
	for _, tc := range testutil.IngestPrefixCases() {
		t.Run(tc.Name, func(t *testing.T) {
			require.Equal(t, tc.Want, ingestPrefixFromSourceKey(tc.SourceKey))
		})
	}
}
