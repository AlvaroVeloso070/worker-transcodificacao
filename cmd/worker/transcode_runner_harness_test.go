// Apoio aos testes de processJob: um job reivindicado num Postgres real, um
// storage em memória e executáveis falsos no lugar do ffprobe e do ffmpeg.
package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/metrics"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

const (
	harnessIngestBucket = "entrada"
	harnessMediaBucket  = "midia"

	// previousError é o last_error de uma tentativa anterior, para mostrar
	// quais caminhos o preservam e quais o substituem.
	previousError = "falha da tentativa anterior"

	// Vídeo de 4,6s, 1280x720 a 30 fps, com duas faixas de áudio. O ladder
	// dele tem 720p30 e 480p30, as qualidades que ffmpegStub gera.
	probeOfVideo = `{"streams":[` +
		`{"codec_type":"video","width":1280,"height":720,"avg_frame_rate":"30/1"},` +
		`{"codec_type":"audio"},{"codec_type":"audio"}],` +
		`"format":{"duration":"4.6","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`
)

// ffmpegStub cria os mesmos arquivos que o ffmpeg criaria em cada chamada de
// Encode, que sempre recebe a saída como último argumento. O mezanino feito
// da variante é bem maior que o feito do original, então o segundo é
// escolhido. O progresso informa 52% e, em seguida, 100%.
const ffmpegStub = `for out; do :; done
case "$out" in
*/index.m3u8)
	echo out_time_ms=2400000
	echo out_time_ms=4600000
	for name in 720p30 480p30 audio; do
		mkdir -p "$name"
		printf init > "$name/init.mp4"
		printf segmento > "$name/seg-00000.m4s"
		printf playlist > "$name/index.m3u8"
	done
	printf principal > master.m3u8
	;;
*/mezzanine-from-variant.mp4) printf '%2048s' '' > "$out" ;;
*/mezzanine-from-source.mp4) printf mezanino > "$out" ;;
*) printf capa > "$out" ;;
esac`

// jobSeed diz como o job está no banco antes de ser reivindicado. Sem
// declaredSeconds, a duração declarada fica nula e não é comparada com a
// medida.
type jobSeed struct {
	attempts        int
	declaredSeconds int32
	trimStartMs     *int32
	trimEndMs       *int32
}

// jobHarness é um job já reivindicado pelo runner, pronto para processJob.
// Por padrão, tudo funciona e o job termina com sucesso; cada teste muda só
// a etapa que interessa.
type jobHarness struct {
	pool   *pgxpool.Pool
	store  *memoryStore
	logs   *logRecorder
	runner *TranscodeRunner
	job    media.TranscodeJob

	// ctx é o contexto do processo, e sigterm o cancela.
	ctx     context.Context
	sigterm context.CancelFunc

	scratchRoot   string
	binDir        string
	metricsBefore map[string]float64
}

// newJobHarness apaga os jobs dos subtestes anteriores, que usam o mesmo
// banco: um job devolvido à fila seria reivindicado no lugar do novo.
//
// Troca o logger padrão do processo, então os testes que a usam não podem
// rodar em paralelo.
func newJobHarness(t *testing.T, pool *pgxpool.Pool, seed jobSeed) *jobHarness {
	t.Helper()
	ctx, sigterm := context.WithCancel(context.Background())
	t.Cleanup(sigterm)

	_, err := pool.Exec(ctx, `TRUNCATE clips CASCADE`)
	require.NoError(t, err)

	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)
	// O id do prefixo de entrada não é o do clipe.
	asset := testutil.NewMedia(clipID).WithStatus("queued").
		WithSourceKey("ingest/" + uuid.NewString() + "/source.mp4")
	if seed.declaredSeconds > 0 {
		asset = asset.WithDurationSeconds(seed.declaredSeconds)
	}
	asset.Insert(t, pool)
	_, err = pool.Exec(ctx, `
		INSERT INTO transcode_jobs (clip_id, attempts, last_error, trim_start_ms, trim_end_ms)
		VALUES ($1, $2, $3, $4, $5)`,
		clipID, seed.attempts, previousError, seed.trimStartMs, seed.trimEndMs)
	require.NoError(t, err)

	h := &jobHarness{
		pool:        pool,
		store:       &memoryStore{objects: map[string]string{}},
		ctx:         ctx,
		sigterm:     sigterm,
		scratchRoot: t.TempDir(),
		binDir:      t.TempDir(),
	}
	h.stubFFprobe(t, "printf '%s' '"+probeOfVideo+"'")
	h.stubFFmpeg(t, ffmpegStub)

	mediaSvc := media.NewService(media.NewPostgresRepository(pool), h.store, media.ServiceConfig{
		IngestBucket:           harnessIngestBucket,
		MediaBucket:            harnessMediaBucket,
		TranscodeLeaseDuration: 30 * time.Minute,
	})
	h.runner = NewTranscodeRunner(
		pool, mediaSvc, h.store,
		transcode.NewProber(filepath.Join(h.binDir, "ffprobe")),
		transcode.NewEncoder(filepath.Join(h.binDir, "ffmpeg")),
		TranscodeRunnerConfig{
			IngestBucket:         harnessIngestBucket,
			MediaBucket:          harnessMediaBucket,
			ScratchDir:           h.scratchRoot,
			Concurrency:          1,
			MinFreeBytes:         0,
			LadderConfig:         media.LadderConfig{Codec: media.CodecH264, Bitrates: media.DefaultLadderBitrates(media.CodecH264)},
			ShutdownDrainTimeout: 30 * time.Second,
		},
	)

	h.job, err = mediaSvc.ClaimTranscodeJob(ctx, h.runner.id)
	require.NoError(t, err)
	require.Equal(t, clipID, h.job.ClipID)
	h.store.objects[h.sourcePath()] = "original"

	h.metricsBefore = transcodeMetrics(t)
	h.logs = captureLogs(t)
	return h
}

// run executa processJob até o fim, na goroutine do teste.
func (h *jobHarness) run() {
	h.runner.processJob(h.ctx, h.job)
}

// start executa processJob em outra goroutine e devolve um canal fechado no
// fim. A limpeza espera a goroutine terminar, para que um teste que falhou no
// meio não interfira no seguinte.
func (h *jobHarness) start(t *testing.T) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.run()
	}()
	t.Cleanup(func() {
		h.sigterm()
		<-done
	})
	return done
}

// waitDone espera o canal devolvido por start.
func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("processJob never returned after being interrupted")
	}
}

// waitGoroutine espera até haver want goroutines no método do runner.
// heartbeatLoop e shutdownWatcher cancelam jobCtx antes de terminar, então
// esperar o fim de uma delas garante que o cancelamento já aconteceu.
func waitGoroutine(t *testing.T, method string, want int) {
	t.Helper()
	require.Eventually(t, func() bool {
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		return bytes.Count(stacks, []byte("(*TranscodeRunner)."+method+"(")) == want
	}, 5*time.Second, 5*time.Millisecond, "want %d goroutine(s) in %s", want, method)
}

func (h *jobHarness) stubFFprobe(t *testing.T, script string) {
	t.Helper()
	h.writeStub(t, "ffprobe", script)
}

// stubFFmpeg grava os argumentos de cada chamada antes de executar script.
// Veja ffmpegCalls.
func (h *jobHarness) stubFFmpeg(t *testing.T, script string) {
	t.Helper()
	h.writeStub(t, "ffmpeg", "echo \"$*\" >> '"+filepath.Join(h.binDir, "ffmpeg.calls")+"'\n"+script)
}

func (h *jobHarness) writeStub(t *testing.T, name, script string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(h.binDir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755))
}

// blockingStub cria um arquivo para avisar que começou e espera ser
// encerrado. O exec é necessário: se o sleep fosse um processo filho, ele
// manteria a saída aberta depois da morte do shell, e cmd.Wait ficaria preso.
func (h *jobHarness) blockingStub() (script string, started func() bool) {
	marker := filepath.Join(h.binDir, "started")
	return ": > '" + marker + "'\nexec sleep 60", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	}
}

// ffmpegCalls devolve os argumentos de cada chamada ao ffmpeg, na ordem.
func (h *jobHarness) ffmpegCalls(t *testing.T) []string {
	t.Helper()
	calls, err := os.ReadFile(filepath.Join(h.binDir, "ffmpeg.calls"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(calls)), "\n")
}

// sourcePath é o original no storage, no formato usado por memoryStore.
func (h *jobHarness) sourcePath() string {
	return harnessIngestBucket + "/" + h.job.SourceKey
}

// mediaPath é um arquivo publicado, no formato usado por memoryStore.
func (h *jobHarness) mediaPath(relPath string) string {
	return harnessMediaBucket + "/" + h.job.StoragePrefix + relPath
}

// jobScratchDir é o diretório temporário do job.
func (h *jobHarness) jobScratchDir() string {
	return filepath.Join(h.scratchRoot, h.job.ID.String())
}

// jobState é o que processJob deixa no banco. Um texto nulo vira "".
type jobState struct {
	job       string
	attempts  int
	lockedBy  string
	hasLease  bool
	delayed   bool // run_after no futuro
	lastError string

	asset      string
	assetError string
	clip       string
}

func (h *jobHarness) state(t *testing.T) jobState {
	t.Helper()
	var s jobState
	require.NoError(t, h.pool.QueryRow(context.Background(), `
		SELECT j.status, j.attempts, COALESCE(j.locked_by, ''), j.lease_expires_at IS NOT NULL,
		       j.run_after > now(), COALESCE(j.last_error, ''),
		       m.status, COALESCE(m.error_message, ''), c.status
		FROM transcode_jobs j
		JOIN media_assets m ON m.clip_id = j.clip_id
		JOIN clips c ON c.id = j.clip_id
		WHERE j.id = $1`, h.job.ID,
	).Scan(&s.job, &s.attempts, &s.lockedBy, &s.hasLease, &s.delayed, &s.lastError,
		&s.asset, &s.assetError, &s.clip))
	return s
}

// requeuedState é o estado depois de uma falha que ainda permite outra
// tentativa.
func requeuedState(attempts int, message string) jobState {
	return jobState{
		job: "queued", attempts: attempts, delayed: true, lastError: message,
		asset: "queued", clip: "uploading",
	}
}

// failedState é o estado depois da terceira falha, que é definitiva.
func failedState(message string) jobState {
	return jobState{
		job: "failed", attempts: 3, lastError: message,
		asset: "failed", assetError: message, clip: "failed",
	}
}

// releasedState é o estado de um job devolvido à fila no desligamento: pode
// ser pego na hora, e a tentativa não conta.
func releasedState(attempts int) jobState {
	return jobState{
		job: "queued", attempts: attempts, lastError: previousError,
		asset: "queued", clip: "uploading",
	}
}

// succeededState é o estado de um job concluído. O dono e o lease continuam
// na linha.
func (h *jobHarness) succeededState() jobState {
	return jobState{
		job: "succeeded", lockedBy: h.runner.id, hasLease: true, lastError: previousError,
		asset: "ready", clip: "published",
	}
}

// takeOver passa o job para outro worker, como se o lease tivesse vencido, o
// reaper tivesse contado a tentativa e outro worker tivesse pegado o job.
// Faz tudo num só UPDATE: separados, um heartbeat entre eles renovaria o
// lease. Devolve o conteúdo das linhas, para o teste provar que o worker
// antigo não as altera.
func (h *jobHarness) takeOver(t *testing.T) string {
	t.Helper()
	tag, err := h.pool.Exec(context.Background(), `
		UPDATE transcode_jobs
		SET locked_by = 'outro-worker', lease_expires_at = now() + interval '30 minutes',
		    attempts = attempts + 1, progress = 7, updated_at = now()
		WHERE id = $1 AND locked_by = $2 AND status = 'running'`, h.job.ID, h.runner.id)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected(), "the runner must own the job before losing it")
	return h.rows(t)
}

// rows devolve todas as colunas do job, da mídia e do clipe, inclusive
// updated_at, então qualquer UPDATE aparece na comparação.
func (h *jobHarness) rows(t *testing.T) string {
	t.Helper()
	var rows string
	require.NoError(t, h.pool.QueryRow(context.Background(), `
		SELECT jsonb_pretty(jsonb_build_array(to_jsonb(j), to_jsonb(m), to_jsonb(c)))
		FROM transcode_jobs j
		JOIN media_assets m ON m.clip_id = j.clip_id
		JOIN clips c ON c.id = j.clip_id
		WHERE j.id = $1`, h.job.ID,
	).Scan(&rows))
	return rows
}

// requireSourceKept confere que o original continua no storage e que nada
// tentou apagar o bucket de entrada.
func (h *jobHarness) requireSourceKept(t *testing.T) {
	t.Helper()
	require.Contains(t, h.store.paths(), h.sourcePath(), "the source must survive")
	for _, op := range h.store.writes() {
		require.NotContains(t, op, "DELETE "+harnessIngestBucket+"/", "nothing may try to delete the source")
	}
}

func (h *jobHarness) requireScratchRemoved(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(h.scratchRoot)
	require.NoError(t, err)
	require.Empty(t, entries, "the job's scratch directory must be removed")
}

// requireMetrics confere quanto cada métrica de transcodificação mudou desde
// newJobHarness. As que não mudaram não podem aparecer em want.
func (h *jobHarness) requireMetrics(t *testing.T, want map[string]float64) {
	t.Helper()
	got := map[string]float64{}
	for series, value := range transcodeMetrics(t) {
		if delta := value - h.metricsBefore[series]; delta != 0 {
			got[series] = delta
		}
	}
	if want == nil {
		want = map[string]float64{}
	}
	require.Equal(t, want, got)
}

// terminalFailureMetrics são as métricas de uma falha definitiva.
func terminalFailureMetrics(message string) map[string]float64 {
	return map[string]float64{
		`worker_transcode_jobs_total{outcome="failure"}`:            1,
		`worker_transcode_failures_total{reason="` + message + `"}`: 1,
	}
}

// successMetrics são as métricas de um job concluído.
func successMetrics() map[string]float64 {
	return map[string]float64{
		`worker_transcode_jobs_total{outcome="success"}`: 1,
		`worker_transcode_duration_seconds_count`:        1,
	}
}

// transcodeMetrics lê de /metrics as séries que processJob atualiza. Da
// duração, só a contagem é previsível.
func transcodeMetrics(t *testing.T) map[string]float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))

	series := map[string]float64{}
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if !strings.HasPrefix(line, "worker_transcode_jobs_total{") &&
			!strings.HasPrefix(line, "worker_transcode_failures_total{") &&
			!strings.HasPrefix(line, "worker_transcode_duration_seconds_count") {
			continue
		}
		sep := strings.LastIndex(line, " ") // o rótulo reason também tem espaços
		value, err := strconv.ParseFloat(line[sep+1:], 64)
		require.NoError(t, err)
		series[line[:sep]] = value
	}
	return series
}

// logRecorder guarda o nível e a mensagem de cada registro de log, na ordem,
// sem os atributos.
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

// captureLogs troca o logger padrão até o fim do teste. slog.SetDefault
// também redireciona o pacote log, e restaurar só o slog não desfaz isso.
func captureLogs(t *testing.T) *logRecorder {
	t.Helper()
	recorder := &logRecorder{}
	previous, output, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(recorder))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(output)
		log.SetFlags(flags)
	})
	return recorder
}

func (r *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *logRecorder) Handle(_ context.Context, record slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, record.Level.String()+" "+record.Message)
	return nil
}

func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }

func (r *logRecorder) WithGroup(string) slog.Handler { return r }

func (r *logRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lines...)
}

// failingRepo é um Repository em que renovar o lease sempre falha, como num
// erro do banco. Com failErr, registrar a falha do job também falha.
type failingRepo struct {
	media.Repository
	failErr error
}

func (r failingRepo) HeartbeatTranscodeJob(context.Context, uuid.UUID, string, time.Duration) error {
	return errors.New("database unavailable")
}

func (r failingRepo) FailTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID, message string) (bool, error) {
	if r.failErr != nil {
		return false, r.failErr
	}
	return r.Repository.FailTranscodeJob(ctx, jobID, workerID, message)
}

// heartbeatHookRepo é um Repository que chama onHeartbeat durante cada
// renovação do lease e só depois a executa no banco, com o mesmo contexto.
type heartbeatHookRepo struct {
	media.Repository
	onHeartbeat func(ctx context.Context)
}

func (r heartbeatHookRepo) HeartbeatTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID string, leaseDuration time.Duration) error {
	r.onHeartbeat(ctx)
	return r.Repository.HeartbeatTranscodeJob(ctx, jobID, workerID, leaseDuration)
}

// memoryStore é um storage em memória que registra cada operação, como
// "PUT midia/clips/x/poster.jpg". Como o storage real, recusa uma operação
// cujo contexto já foi cancelado.
type memoryStore struct {
	mu      sync.Mutex
	objects map[string]string // conteúdo de cada "bucket/chave"
	ops     []string

	// onOp, se definido, roda antes de cada operação. Um erro a faz falhar.
	onOp func(op string) error
	// wrapBody, se definido, substitui o conteúdo devolvido por Get.
	wrapBody func(ctx context.Context, body io.Reader) io.Reader
}

func (s *memoryStore) begin(ctx context.Context, op string) error {
	s.mu.Lock()
	s.ops = append(s.ops, op)
	s.mu.Unlock()
	if s.onOp != nil {
		if err := s.onOp(op); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *memoryStore) Put(ctx context.Context, bucket, key string, r io.Reader, _ media.PutOptions) error {
	path := bucket + "/" + key
	if err := s.begin(ctx, "PUT "+path); err != nil {
		return err
	}
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[path] = string(body)
	return nil
}

func (s *memoryStore) Get(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	path := bucket + "/" + key
	if err := s.begin(ctx, "GET "+path); err != nil {
		return nil, err
	}
	s.mu.Lock()
	content, ok := s.objects[path]
	s.mu.Unlock()
	if !ok {
		return nil, media.ErrObjectNotFound
	}
	var body io.Reader = bytes.NewReader([]byte(content))
	if s.wrapBody != nil {
		body = s.wrapBody(ctx, body)
	}
	return io.NopCloser(body), nil
}

func (s *memoryStore) Stat(ctx context.Context, bucket, key string) (media.ObjectInfo, error) {
	path := bucket + "/" + key
	if err := s.begin(ctx, "STAT "+path); err != nil {
		return media.ObjectInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	content, ok := s.objects[path]
	if !ok {
		return media.ObjectInfo{}, media.ErrObjectNotFound
	}
	return media.ObjectInfo{Key: key, Size: int64(len(content))}, nil
}

func (s *memoryStore) List(context.Context, string, string) ([]media.ObjectInfo, error) {
	panic("List not expected in this test")
}

func (s *memoryStore) DeletePrefix(ctx context.Context, bucket, prefix string) error {
	path := bucket + "/" + prefix
	if err := s.begin(ctx, "DELETE "+path); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.objects {
		if strings.HasPrefix(key, path) {
			delete(s.objects, key)
		}
	}
	return nil
}

func (s *memoryStore) PublicURL(string, string) string {
	panic("PublicURL not expected in this test")
}

// recordedOps devolve todas as operações, na ordem.
func (s *memoryStore) recordedOps() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ops...)
}

// writes devolve, na ordem, só as operações que alteram o storage, inclusive
// as que falharam.
func (s *memoryStore) writes() []string {
	var writes []string
	for _, op := range s.recordedOps() {
		if isWrite(op) {
			writes = append(writes, op)
		}
	}
	return writes
}

func isWrite(op string) bool {
	return strings.HasPrefix(op, "PUT ") || strings.HasPrefix(op, "DELETE ")
}

// paths devolve os objetos que estão no storage, em qualquer ordem.
func (s *memoryStore) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := make([]string, 0, len(s.objects))
	for path := range s.objects {
		paths = append(paths, path)
	}
	return paths
}

// readerFunc transforma uma função em io.Reader.
type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
