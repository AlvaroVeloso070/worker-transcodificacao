// Pipeline de transcodificação. O TranscodeRunner pega jobs de
// transcode_jobs, baixa o original do bucket de entrada, processa o arquivo
// com platform/transcode (ffprobe e ffmpeg), publica o resultado no bucket
// de mídia e marca o clipe como publicado. A montagem das dependências e o
// ciclo de vida ficam em main.go.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/metrics"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

const (
	// Valores padrão de heartbeatInterval e reapInterval. No runner eles são
	// campos, e não constantes, para que os testes de integração possam
	// encurtá-los.
	defaultTranscodeHeartbeatInterval = 60 * time.Second
	defaultTranscodeReapInterval      = time.Minute
	transcodeProgressPostgresThrottle = 10 * time.Second
	transcodePollInterval             = 15 * time.Second
	transcodeNotifyChannel            = "transcode_jobs"

	// Mensagens de falha mostradas ao usuário. A mensagem é a mesma em qualquer
	// tentativa, mas só chega ao usuário quando FailTranscodeJob esgota as três.
	msgUnprocessable = "Não conseguimos processar este arquivo."
	msgNoVideo       = "Este arquivo não tem vídeo."
	msgEncodeFailed  = "Não conseguimos processar este clipe. Tente enviar novamente."
	msgInternalError = "Erro interno ao processar o clipe."

	// Valores do rótulo outcome em transcode_jobs_total.
	transcodeOutcomeSuccess = "success"
	transcodeOutcomeFailure = "failure"
)

// TranscodeRunner pega e processa transcode_jobs. Há uma instância por
// processo. Run inicia N goroutines de processamento
// (WORKER_TRANSCODE_CONCURRENCY), a que espera o LISTEN/NOTIFY e o reaper
// de leases, e só retorna quando ctx é cancelado.
type TranscodeRunner struct {
	id           string
	pool         *pgxpool.Pool
	media        *media.Service
	blobs        media.BlobStore
	prober       *transcode.Prober
	encoder      *transcode.Encoder
	ingestBucket string
	mediaBucket  string
	scratchDir   string
	concurrency  int
	minFreeBytes int64
	ladderConfig media.LadderConfig
	profile      transcode.CodecProfile
	// heartbeatInterval e reapInterval começam com os valores padrão acima. São
	// campos para que os testes de integração, no mesmo pacote, possam
	// encurtá-los depois da construção.
	heartbeatInterval time.Duration
	reapInterval      time.Duration
	// shutdownDrainTimeout limita por quanto tempo um job em andamento continua
	// depois do SIGTERM, antes de voltar para a fila. O motivo está no
	// comentário sobre jobCtx em startJobContext.
	shutdownDrainTimeout time.Duration
}

// TranscodeRunnerConfig reúne as configurações de TranscodeRunner.
type TranscodeRunnerConfig struct {
	// IngestBucket guarda o original, e MediaBucket, o resultado publicado.
	IngestBucket string
	MediaBucket  string
	// ScratchDir é onde cada job cria o próprio diretório temporário. Já
	// precisa existir; main.go o cria na inicialização.
	ScratchDir string
	// Concurrency é quantos jobs rodam ao mesmo tempo neste processo.
	Concurrency int
	// MinFreeBytes é o espaço livre exigido em ScratchDir para pegar um job.
	MinFreeBytes int64
	LadderConfig media.LadderConfig
	// ShutdownDrainTimeout é quanto tempo um job em andamento tem para
	// terminar depois do SIGTERM.
	ShutdownDrainTimeout time.Duration
}

// NewTranscodeRunner cria um TranscodeRunner.
func NewTranscodeRunner(
	pool *pgxpool.Pool,
	mediaSvc *media.Service,
	blobs media.BlobStore,
	prober *transcode.Prober,
	encoder *transcode.Encoder,
	config TranscodeRunnerConfig,
) *TranscodeRunner {
	return &TranscodeRunner{
		id:                   "worker-" + uuid.NewString()[:8],
		pool:                 pool,
		media:                mediaSvc,
		blobs:                blobs,
		prober:               prober,
		encoder:              encoder,
		ingestBucket:         config.IngestBucket,
		mediaBucket:          config.MediaBucket,
		scratchDir:           config.ScratchDir,
		concurrency:          config.Concurrency,
		minFreeBytes:         config.MinFreeBytes,
		ladderConfig:         config.LadderConfig,
		profile:              codecProfileFor(config.LadderConfig.Codec),
		heartbeatInterval:    defaultTranscodeHeartbeatInterval,
		reapInterval:         defaultTranscodeReapInterval,
		shutdownDrainTimeout: config.ShutdownDrainTimeout,
	}
}

// codecProfileFor converte o codec do domínio no perfil do ffmpeg. Qualquer
// valor diferente de media.CodecAV1, inclusive vazio, resulta no perfil
// H.264, o padrão de config.Load.
func codecProfileFor(codec media.VideoCodec) transcode.CodecProfile {
	if codec == media.CodecAV1 {
		return transcode.AV1Profile
	}
	return transcode.DefaultProfile
}

// Run bloqueia até ctx ser cancelado. No desligamento, o worker para de
// pegar jobs na hora, e um job em andamento tem até r.shutdownDrainTimeout
// para terminar antes de voltar para a fila, sem contar como tentativa.
func (r *TranscodeRunner) Run(ctx context.Context) {
	wake := newWaker()
	var wg sync.WaitGroup

	wg.Add(1)
	go func() { defer wg.Done(); r.listen(ctx, wake) }()

	wg.Add(1)
	go func() { defer wg.Done(); r.reapLoop(ctx) }()

	for i := 0; i < r.concurrency; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.claimLoop(ctx, wake) }()
	}

	wg.Wait()
}

func (r *TranscodeRunner) claimLoop(ctx context.Context, wake *waker) {
	for {
		if ctx.Err() != nil {
			return
		}

		if !r.hasScratchSpace() {
			slog.WarnContext(ctx, "pouco espaço no disco temporário, nenhum job será pego agora", "worker_id", r.id)
			if !sleepOrDone(ctx, transcodePollInterval) {
				return
			}
			continue
		}

		job, err := r.media.ClaimTranscodeJob(ctx, r.id)
		if err != nil {
			if !errors.Is(err, media.ErrNoTranscodeJobAvailable) {
				slog.ErrorContext(ctx, "reivindicar job de transcodificação", "error", err, "worker_id", r.id)
			}
			if !waitForWakeOrDone(ctx, wake, transcodePollInterval) {
				return
			}
			continue
		}

		r.processJob(ctx, job)
	}
}

// processJob executa um job do início ao fim. Depois que o job é
// reivindicado, nenhuma etapa propaga erro: registra no log e devolve o job
// à fila (desligamento) ou marca a falha. Um job com problema nunca pode
// derrubar o worker, e até um panic vira falha do job.
func (r *TranscodeRunner) processJob(ctx context.Context, job media.TranscodeJob) {
	log := slog.With("job_id", job.ID, "clip_id", job.ClipID, "worker_id", r.id)
	start := time.Now()

	defer func() {
		if rec := recover(); rec != nil {
			log.Error("panic durante o job", "recover", rec)
			r.failJob(context.Background(), job.ID, msgInternalError)
		}
	}()

	scratchDir := filepath.Join(r.scratchDir, job.ID.String())
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		log.Error("criar diretório temporário", "error", err)
		r.failJob(context.Background(), job.ID, msgInternalError)
		return
	}
	defer func() { _ = os.RemoveAll(scratchDir) }()

	jobCtx, stopJobCtx := r.startJobContext(ctx, job.ID, log)
	defer stopJobCtx()

	if ctx.Err() != nil {
		r.releaseJob(context.Background(), job.ID, log)
		return
	}

	paths := jobPaths{
		scratchDir: scratchDir,
		source:     filepath.Join(scratchDir, "source"+filepath.Ext(job.SourceKey)),
		outputDir:  filepath.Join(scratchDir, "out"),
	}

	probe, ok := r.prepareSource(ctx, jobCtx, job, paths.source, log)
	if !ok {
		return
	}

	result, ok := r.encodeSource(ctx, jobCtx, job, paths, probe, log)
	if !ok {
		return
	}

	totalBytes, err := r.publishResult(context.Background(), job, paths.outputDir, result, log)
	if err != nil {
		log.Error("publicar resultado", "error", err)
		r.failJob(context.Background(), job.ID, msgEncodeFailed)
		return
	}

	transcodeResult := r.toTranscodeResult(job.StoragePrefix, probe, result, totalBytes)
	if err := r.media.CompleteTranscodeJob(context.Background(), job.ID, job.ClipID, r.id, transcodeResult); err != nil {
		log.Error("concluir job de transcodificação", "error", err)
		return
	}
	metrics.TranscodeDurationSeconds.Observe(time.Since(start).Seconds())
	metrics.TranscodeJobsTotal.WithLabelValues(transcodeOutcomeSuccess).Inc()

	r.deleteSource(context.Background(), job, log)

	log.Info("job de transcodificação concluído",
		"total_bytes", totalBytes, "renditions", len(result.Renditions), "poster_from_user", result.PosterFromUser)
}

// jobPaths são os caminhos que um job usa no disco. source (o original
// baixado) e outputDir (os arquivos gerados) ficam dentro de scratchDir.
type jobPaths struct {
	scratchDir string
	source     string
	outputDir  string
}

// startJobContext cria jobCtx e inicia o heartbeat e o shutdownWatcher do
// job. Quem chama precisa executar stop no fim do job, o que encerra os dois.
//
// jobCtx controla as etapas que dependem do lease: download, análise e
// codificação. Se o heartbeatLoop não conseguir mais provar que este worker
// é o dono do job, ele cancela o contexto com errHeartbeatLost. Isso encerra
// o ffmpeg em vez de gastar CPU num job que já pode ser de outro worker.
//
// jobCtx e heartbeatCtx partem de context.Background(), e não de ctx, de
// propósito: ctx representa o SIGTERM do processo, e um job em andamento
// deve poder terminar, com heartbeat, mesmo durante uma atualização. Quem
// impõe o limite é o shutdownWatcher: depois do SIGTERM, ele espera
// r.shutdownDrainTimeout e só então cancela jobCtx, o que leva ao caminho
// jobOutcomeReleased. classifyJobInterruption só verifica se ctx terminou,
// e não por que jobCtx foi cancelado.
func (r *TranscodeRunner) startJobContext(ctx context.Context, jobID uuid.UUID, log *slog.Logger) (jobCtx context.Context, stop func()) {
	jobCtx, cancelJob := context.WithCancelCause(context.Background())
	heartbeatCtx, stopHeartbeat := context.WithCancel(context.Background())
	go r.heartbeatLoop(heartbeatCtx, jobID, log, cancelJob) //nolint:gosec // G118: separado de ctx de propósito; veja heartbeatCtx
	go r.shutdownWatcher(ctx, jobCtx, cancelJob)

	return jobCtx, func() {
		stopHeartbeat()
		cancelJob(nil)
	}
}

// prepareSource baixa o original em sourcePath, analisa o arquivo e confere
// se ele pode ser codificado. Devolve false se o job terminou aqui, já com a
// falha ou a interrupção tratada.
func (r *TranscodeRunner) prepareSource(ctx, jobCtx context.Context, job media.TranscodeJob, sourcePath string, log *slog.Logger) (transcode.Probe, bool) {
	if err := r.downloadSource(jobCtx, job, sourcePath); err != nil {
		if r.handleInterruption(ctx, jobCtx, job.ID, log, "job abandonado: lease perdido", err) {
			return transcode.Probe{}, false
		}
		log.Error("baixar original", "error", err)
		r.failJob(context.Background(), job.ID, msgUnprocessable)
		return transcode.Probe{}, false
	}

	probe, err := r.prober.Probe(jobCtx, sourcePath)
	if err != nil {
		if r.handleInterruption(ctx, jobCtx, job.ID, log, "job abandonado: lease perdido", err) {
			return transcode.Probe{}, false
		}
		log.Error("analisar original", "error", err)
		r.failJob(context.Background(), job.ID, msgUnprocessable)
		return transcode.Probe{}, false
	}

	return probe, r.acceptSource(job, probe, log)
}

// acceptSource confere se o original pode ser codificado. Se não puder,
// marca a falha do job e devolve false.
func (r *TranscodeRunner) acceptSource(job media.TranscodeJob, probe transcode.Probe, log *slog.Logger) bool {
	// Precisa vir antes de qualquer ffmpeg ler o arquivo: uma entrada HLS ou
	// concat faria o ffmpeg incluir no clipe outros arquivos do disco do worker.
	if err := transcode.CheckSourceContainer(probe); err != nil {
		log.Warn("container do original recusado", "error", err)
		r.failJob(context.Background(), job.ID, msgUnprocessable)
		return false
	}
	if !probe.HasVideo {
		log.Warn("original sem vídeo")
		r.failJob(context.Background(), job.ID, msgNoVideo)
		return false
	}
	if job.DeclaredDurationSeconds > 0 && transcode.DurationDiverges(probe.DurationSeconds, job.DeclaredDurationSeconds) {
		log.Warn("duração medida diferente da declarada",
			"probed", probe.DurationSeconds, "declared", job.DeclaredDurationSeconds)
		r.failJob(context.Background(), job.ID, msgUnprocessable)
		return false
	}
	return true
}

// encodeSource codifica o original em paths.outputDir. Devolve false se o
// job terminou aqui, já com a falha ou a interrupção tratada.
func (r *TranscodeRunner) encodeSource(ctx, jobCtx context.Context, job media.TranscodeJob, paths jobPaths, probe transcode.Probe, log *slog.Logger) (transcode.Result, bool) {
	variants := toTranscodeVariants(media.Ladder(probe.Height, probe.FPS, r.ladderConfig))
	userPosterPath := r.fetchUserPoster(jobCtx, job, paths.scratchDir, log)

	result, err := r.encoder.Encode(jobCtx, transcode.EncodeParams{
		InputPath:             paths.source,
		OutputDir:             paths.outputDir,
		Variants:              variants,
		SourceDurationSeconds: probe.DurationSeconds,
		SourceWidth:           probe.Width,
		SourceHeight:          probe.Height,
		TrimStartSeconds:      millisToSeconds(job.TrimStartMs),
		TrimEndSeconds:        millisToSeconds(job.TrimEndMs),
		Profile:               r.profile,
		AudioTracks:           probe.AudioTracks,
		UserPosterPath:        userPosterPath,
		OnProgress:            r.progressRecorder(job.ID, log),
	})
	if err != nil {
		if r.handleInterruption(ctx, jobCtx, job.ID, log, "job abandonado: lease perdido, codificação cancelada", err) {
			return transcode.Result{}, false
		}
		log.Error("codificar", "error", err)
		r.failJob(context.Background(), job.ID, msgEncodeFailed)
		return transcode.Result{}, false
	}
	return result, true
}

// progressRecorder devolve a função que grava no banco o progresso da
// codificação. Ela grava a primeira chamada e ignora as que vierem menos de
// transcodeProgressPostgresThrottle depois da última gravação.
func (r *TranscodeRunner) progressRecorder(jobID uuid.UUID, log *slog.Logger) func(pct int) {
	lastPostgresProgress := time.Now().Add(-transcodeProgressPostgresThrottle)
	var progressMu sync.Mutex
	return func(pct int) {
		progressMu.Lock()
		defer progressMu.Unlock()
		if time.Since(lastPostgresProgress) < transcodeProgressPostgresThrottle {
			return
		}
		lastPostgresProgress = time.Now()
		if err := r.media.RecordTranscodeProgress(context.Background(), jobID, r.id, int32(pct)); err != nil {
			log.Warn("gravar progresso do job", "error", err)
		}
	}
}

// publishResult limpa o destino, publica nele os arquivos de outputDir e
// devolve o total de bytes publicados.
func (r *TranscodeRunner) publishResult(ctx context.Context, job media.TranscodeJob, outputDir string, result transcode.Result, log *slog.Logger) (int64, error) {
	// Idempotência: uma tentativa anterior pode ter parado no meio da
	// publicação. Limpar o destino antes evita que sobrem segmentos dela.
	if err := r.blobs.DeletePrefix(ctx, r.mediaBucket, job.StoragePrefix); err != nil {
		log.Warn("limpar destino antes da publicação", "error", err)
	}

	return r.uploadResult(ctx, job, outputDir, result)
}

// toTranscodeResult reúne o que CompleteTranscodeJob grava no banco.
func (r *TranscodeRunner) toTranscodeResult(storagePrefix string, probe transcode.Probe, result transcode.Result, totalBytes int64) media.TranscodeResult {
	return media.TranscodeResult{
		DurationSeconds:     int32(probe.DurationSeconds + 0.5),
		Width:               probe.Width,
		Height:              probe.Height,
		FPS:                 probe.FPS,
		MezzanineKey:        storagePrefix + result.MezzanineRelPath,
		MezzanineBytes:      result.MezzanineBytes,
		MezzanineFromSource: result.MezzanineFromSource,
		PosterKey:           storagePrefix + result.PosterRelPath,
		HLSMasterKey:        storagePrefix + result.MasterRelPath,
		TotalBytes:          totalBytes,
		Renditions:          toRenditionResults(storagePrefix, result.Renditions),
		VideoCodec:          r.ladderConfig.Codec,
		AudioTrackCount:     probe.AudioTracks,
	}
}

// deleteSource apaga o original. O sucesso é o único caminho em que o worker
// faz isso: numa falha definitiva, o arquivo fica até o clipe ser apagado.
// Se a remoção falhar, o erro só vai para o log.
func (r *TranscodeRunner) deleteSource(ctx context.Context, job media.TranscodeJob, log *slog.Logger) {
	if prefix := ingestPrefixFromSourceKey(job.SourceKey); prefix != "" {
		if err := r.blobs.DeletePrefix(ctx, r.ingestBucket, prefix); err != nil {
			log.Warn("apagar original", "error", err)
		}
	}
}

// fetchUserPoster baixa para o disco a capa escolhida pelo usuário, se
// houver. Nunca faz o job falhar: se a capa não existir ou se houver
// qualquer erro, registra no log e devolve "", e Encoder.poster extrai uma
// capa do vídeo. O arquivo é poster.jpg, no mesmo prefixo do original.
func (r *TranscodeRunner) fetchUserPoster(ctx context.Context, job media.TranscodeJob, scratchDir string, log *slog.Logger) string {
	prefix := ingestPrefixFromSourceKey(job.SourceKey)
	if prefix == "" {
		return ""
	}
	posterKey := prefix + "poster.jpg"

	if _, err := r.blobs.Stat(ctx, r.ingestBucket, posterKey); err != nil {
		if !errors.Is(err, media.ErrObjectNotFound) {
			log.Warn("consultar capa do usuário", "error", err)
		}
		return ""
	}

	body, err := r.blobs.Get(ctx, r.ingestBucket, posterKey)
	if err != nil {
		log.Warn("baixar capa do usuário", "error", err)
		return ""
	}
	defer func() { _ = body.Close() }()

	destPath := filepath.Join(scratchDir, "user-poster.jpg")
	f, err := os.Create(destPath)
	if err != nil {
		log.Warn("criar arquivo temporário da capa", "error", err)
		return ""
	}
	defer func() { _ = f.Close() }()

	if _, err := io.Copy(f, body); err != nil {
		log.Warn("gravar arquivo temporário da capa", "error", err)
		return ""
	}
	return destPath
}

// ingestPrefixFromSourceKey converte ingest/{id}/source.ext em ingest/{id}/.
// Para uma chave vazia ou fora desse formato, devolve "", para que
// DeletePrefix nunca apague o bucket de entrada inteiro. O id do prefixo
// não é o do clipe, então só dá para obtê-lo a partir de source_key.
func ingestPrefixFromSourceKey(sourceKey string) string {
	dir := filepath.ToSlash(filepath.Dir(sourceKey))
	if dir == "." || dir == "/" || dir == "ingest" {
		return ""
	}
	if !strings.HasPrefix(dir, "ingest/") {
		return ""
	}
	if !strings.HasSuffix(dir, "/") {
		dir += "/"
	}
	return dir
}

func millisToSeconds(ms *int32) *float64 {
	if ms == nil {
		return nil
	}
	s := float64(*ms) / 1000
	return &s
}

func (r *TranscodeRunner) downloadSource(ctx context.Context, job media.TranscodeJob, destPath string) error {
	body, err := r.blobs.Get(ctx, r.ingestBucket, job.SourceKey)
	if err != nil {
		return fmt.Errorf("get source object %s: %w", job.SourceKey, err)
	}
	defer func() { _ = body.Close() }()

	f, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("create scratch file: %w", err)
	}
	defer func() { _ = f.Close() }()

	if _, err := io.Copy(f, body); err != nil {
		return fmt.Errorf("write scratch file: %w", err)
	}
	return nil
}

// uploadResult publica os arquivos gerados por Encode nesta ordem: mezanino
// e capa, que não fazem parte do HLS; segmentos de cada qualidade; playlists
// de cada qualidade; e, por último, a playlist principal. Uma playlist que
// aponta para segmentos que ainda não existem é pior que uma desatualizada.
// O grupo de áudio (result.AudioRelPath, hls/audio/) segue a mesma ordem,
// porque todas as qualidades dependem dele.
func (r *TranscodeRunner) uploadResult(ctx context.Context, job media.TranscodeJob, outputDir string, result transcode.Result) (int64, error) {
	var total int64

	put := func(relPath string) error {
		localPath := filepath.Join(outputDir, filepath.FromSlash(relPath))
		info, err := os.Stat(localPath)
		if err != nil {
			return fmt.Errorf("stat %s: %w", relPath, err)
		}
		f, err := os.Open(localPath)
		if err != nil {
			return fmt.Errorf("open %s: %w", relPath, err)
		}
		defer func() { _ = f.Close() }()

		key := job.StoragePrefix + relPath
		if err := r.blobs.Put(ctx, r.mediaBucket, key, f, media.PutOptions{
			ContentType:  contentTypeFor(relPath),
			CacheControl: "public, max-age=31536000, immutable",
		}); err != nil {
			return fmt.Errorf("upload %s: %w", relPath, err)
		}
		total += info.Size()
		return nil
	}

	if err := put(result.MezzanineRelPath); err != nil {
		return 0, err
	}
	if err := put(result.PosterRelPath); err != nil {
		return 0, err
	}

	playlists := make([]string, 0, len(result.Renditions)+1)
	for _, rendition := range result.Renditions {
		playlists = append(playlists, rendition.PlaylistRelPath)
	}
	playlists = append(playlists, result.AudioRelPath)

	for _, playlistRelPath := range playlists {
		dir := filepath.ToSlash(filepath.Dir(playlistRelPath))
		entries, err := os.ReadDir(filepath.Join(outputDir, filepath.FromSlash(dir)))
		if err != nil {
			return 0, fmt.Errorf("read variant dir %s: %w", dir, err)
		}
		for _, entry := range entries {
			if entry.Name() == "index.m3u8" {
				continue // as playlists vão depois de todos os segmentos.
			}
			if err := put(dir + "/" + entry.Name()); err != nil {
				return 0, err
			}
		}
	}

	for _, playlistRelPath := range playlists {
		if err := put(playlistRelPath); err != nil {
			return 0, err
		}
	}

	if err := put(result.MasterRelPath); err != nil {
		return 0, err
	}

	return total, nil
}

func contentTypeFor(relPath string) string {
	switch {
	case strings.HasSuffix(relPath, ".m3u8"):
		return "application/vnd.apple.mpegurl"
	case strings.HasSuffix(relPath, ".mp4"):
		return "video/mp4"
	case strings.HasSuffix(relPath, ".m4s"):
		return "video/iso.segment"
	case strings.HasSuffix(relPath, ".jpg"):
		return "image/jpeg"
	default:
		return "application/octet-stream"
	}
}

func toTranscodeVariants(specs []media.RenditionSpec) []transcode.Variant {
	out := make([]transcode.Variant, len(specs))
	for i, s := range specs {
		out[i] = transcode.Variant{
			Name:       s.Name,
			Height:     s.Height,
			FPS:        s.FPS,
			CRF:        s.CRF,
			MaxRateBPS: s.MaxRateBPS,
			BufsizeBPS: s.BufsizeBPS,
			GOPFrames:  s.GOPFrames,
		}
	}
	return out
}

func toRenditionResults(storagePrefix string, outputs []transcode.RenditionOutput) []media.RenditionResult {
	out := make([]media.RenditionResult, len(outputs))
	for i, o := range outputs {
		out[i] = media.RenditionResult{
			Name:         o.Name,
			Width:        o.Width,
			Height:       o.Height,
			FPS:          o.FPS,
			BandwidthBPS: o.BandwidthBPS,
			PlaylistKey:  storagePrefix + o.PlaylistRelPath,
			Bytes:        o.Bytes,
		}
	}
	return out
}

// errHeartbeatLost é a causa usada pelo heartbeatLoop para cancelar jobCtx
// quando o worker não consegue mais provar que tem o lease. Com ela,
// classifyJobInterruption separa a perda do lease de um desligamento.
var errHeartbeatLost = errors.New("heartbeat lost job ownership")

// errShutdownDrainExpired é a causa usada para cancelar jobCtx quando o job
// ainda está rodando r.shutdownDrainTimeout depois do SIGTERM. O tratamento
// é o mesmo de qualquer desligamento (jobOutcomeReleased); a causa só
// registra o motivo.
var errShutdownDrainExpired = errors.New("shutdown drain timeout expired")

// shutdownWatcher aplica r.shutdownDrainTimeout ao job. Veja watchShutdown.
func (r *TranscodeRunner) shutdownWatcher(ctx, jobCtx context.Context, cancelJob context.CancelCauseFunc) {
	watchShutdown(ctx, jobCtx, cancelJob, r.shutdownDrainTimeout)
}

// heartbeatLoop renova o lease de jobID a cada r.heartbeatInterval. Se a
// renovação falhar, este worker não consegue mais provar que é o dono do
// job, e outro pode já tê-lo pego. Por isso cancela jobCtx, o que encerra o
// ffmpeg, e para, porque não há mais o que renovar.
func (r *TranscodeRunner) heartbeatLoop(ctx context.Context, jobID uuid.UUID, log *slog.Logger, cancelJob context.CancelCauseFunc) {
	ticker := time.NewTicker(r.heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := r.media.HeartbeatTranscodeJob(context.Background(), jobID, r.id); err != nil {
				log.Warn("heartbeat falhou, cancelando o job em andamento", "error", err)
				cancelJob(errHeartbeatLost)
				return
			}
		}
	}
}

// jobOutcome diz por que uma etapa de processJob foi interrompida e,
// portanto, o que é seguro fazer com o job.
type jobOutcome int

const (
	// jobOutcomeFailed é o padrão: um erro real de processamento, tratado por
	// quem chamou, com failJob.
	jobOutcomeFailed jobOutcome = iota
	// jobOutcomeReleased é o desligamento do worker (ctx cancelado): o job ainda
	// é dele e pode voltar para a fila.
	jobOutcomeReleased
	// jobOutcomeAbandoned é a perda do lease (jobCtx cancelado com
	// errHeartbeatLost). Outro worker pode já ser o dono, então não é seguro
	// liberar o job nem marcar a falha; só resta parar.
	jobOutcomeAbandoned
)

func classifyJobInterruption(ctx, jobCtx context.Context) jobOutcome {
	if ctx.Err() != nil {
		return jobOutcomeReleased
	}
	if errors.Is(context.Cause(jobCtx), errHeartbeatLost) {
		return jobOutcomeAbandoned
	}
	return jobOutcomeFailed
}

// handleInterruption trata o erro err de uma etapa que foi interrompida e
// devolve true: no desligamento, devolve o job à fila; na perda do lease, só
// registra abandonedMsg no log. Devolve false quando o erro é da própria
// etapa, e quem chamou marca a falha.
func (r *TranscodeRunner) handleInterruption(ctx, jobCtx context.Context, jobID uuid.UUID, log *slog.Logger, abandonedMsg string, err error) bool {
	switch classifyJobInterruption(ctx, jobCtx) {
	case jobOutcomeReleased:
		r.releaseJob(context.Background(), jobID, log)
		return true
	case jobOutcomeAbandoned:
		log.Warn(abandonedMsg, "error", err)
		return true
	default:
		return false
	}
}

func (r *TranscodeRunner) reapLoop(ctx context.Context) {
	ticker := time.NewTicker(r.reapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reaped, deadLettered, err := r.media.ReapExpiredTranscodeLeases(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "recuperar jobs com lease vencido", "error", err)
				continue
			}
			if reaped > 0 {
				metrics.TranscodeJobsReapedTotal.Add(float64(reaped))
				metrics.TranscodeJobsDeadLetteredTotal.Add(float64(deadLettered))
				slog.InfoContext(ctx, "jobs com lease vencido recuperados", "count", reaped, "dead_lettered", deadLettered)
			}
		}
	}
}

// failJob registra uma tentativa que falhou. Não apaga o original: ele fica
// até o sucesso ou até o clipe ser apagado, mesmo depois da terceira e
// última tentativa. Se o job voltar para a fila, o NOTIFY do UPDATE acorda
// os workers, e o poll de 15s cobre uma notificação perdida.
func (r *TranscodeRunner) failJob(ctx context.Context, jobID uuid.UUID, message string) {
	terminal, err := r.media.FailTranscodeJob(ctx, jobID, message)
	if err != nil {
		slog.ErrorContext(ctx, "registrar falha do job", "job_id", jobID, "error", err)
		return
	}
	// As duas métricas contam só falhas definitivas (a terceira tentativa), e
	// não cada volta para a fila. FailTranscodeJob informa essa diferença.
	if terminal {
		metrics.TranscodeFailuresTotal.WithLabelValues(message).Inc()
		metrics.TranscodeJobsTotal.WithLabelValues(transcodeOutcomeFailure).Inc()
	}
}

func (r *TranscodeRunner) releaseJob(ctx context.Context, jobID uuid.UUID, log *slog.Logger) {
	if err := r.media.ReleaseTranscodeJob(ctx, jobID, r.id); err != nil {
		log.Error("devolver job à fila", "error", err)
	}
}

// hasScratchSpace confere o espaço livre antes de pegar um job, porque o
// worker baixa o original inteiro. Veja scratchSpaceAvailable.
func (r *TranscodeRunner) hasScratchSpace() bool {
	return scratchSpaceAvailable(r.scratchDir, r.minFreeBytes)
}

// listen mantém uma conexão dedicada em LISTEN no canal
// transcodeNotifyChannel e acorda todas as goroutines a cada notificação. Os
// gatilhos de INSERT e de UPDATE para 'queued' notificam esse canal, então
// tanto um job novo quanto uma nova tentativa acordam o worker. O poll de
// 15s em claimLoop cobre notificações perdidas. O conteúdo da notificação
// não é lido: ela só diz "tente pegar um job", e o SKIP LOCKED torna
// inofensiva uma notificação repetida.
func (r *TranscodeRunner) listen(ctx context.Context, wake *waker) {
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := r.pool.Acquire(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.ErrorContext(ctx, "obter conexão para o LISTEN", "error", err)
			if !sleepOrDone(ctx, transcodePollInterval) {
				return
			}
			continue
		}

		if _, err := conn.Exec(ctx, "LISTEN "+transcodeNotifyChannel); err != nil {
			slog.ErrorContext(ctx, "executar LISTEN transcode_jobs", "error", err)
			conn.Release()
			if !sleepOrDone(ctx, transcodePollInterval) {
				return
			}
			continue
		}

		for {
			if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
				break
			}
			wake.broadcast()
		}
		conn.Release()
	}
}

// waker avisa várias goroutines ao mesmo tempo usando um canal. wait devolve
// o canal atual; broadcast o fecha, acordando quem espera, e cria outro.
type waker struct {
	mu sync.Mutex
	ch chan struct{}
}

func newWaker() *waker {
	return &waker{ch: make(chan struct{})}
}

func (w *waker) wait() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ch
}

func (w *waker) broadcast() {
	w.mu.Lock()
	defer w.mu.Unlock()
	close(w.ch)
	w.ch = make(chan struct{})
}

func waitForWakeOrDone(ctx context.Context, wake *waker, timeout time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-wake.wait():
		return true
	case <-time.After(timeout):
		return true
	}
}

func sleepOrDone(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
