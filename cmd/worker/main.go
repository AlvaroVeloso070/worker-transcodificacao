// Command worker transcodifica clipes para HLS com segmentos fmp4 e remove
// do storage os arquivos de clipes apagados.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/config"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/metrics"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/storage/s3compat"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

// deletionQueueInterval é o intervalo entre as tentativas de remover do
// storage os arquivos pendentes. É curto porque um arquivo que sobra ocupa
// espaço, e a fila tem pouco volume.
const deletionQueueInterval = time.Minute

// metricsUpdateInterval é o intervalo de atualização dos gauges que não são
// atualizados na hora por um evento (StorageBytesUsed, TranscodeQueueDepth e
// MediaDeletionQueueDepth).
const metricsUpdateInterval = 30 * time.Second

func main() {
	// A imagem distroless não tem shell, então o HEALTHCHECK do Docker executa
	// este próprio binário, em vez de curl ou wget.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(runHealthcheck())
	}
	if err := run(); err != nil {
		slog.Error("worker encerrado com erro", "error", err)
		os.Exit(1)
	}
}

// runHealthcheck atende o healthcheck do Docker. Consulta o /metrics do
// próprio worker, o único endpoint HTTP que ele tem.
func runHealthcheck() int {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("healthcheck: carregar configuração", "error", err)
		return 1
	}
	if err := checkHealthy(healthcheckURL(cfg.MetricsAddr, "/metrics")); err != nil {
		slog.Error("healthcheck falhou", "error", err)
		return 1
	}
	return 0
}

// healthcheckURL transforma um endereço de http.Server (muitas vezes só
// ":9090", sem host) numa URL acessível de dentro do próprio container.
func healthcheckURL(addr, path string) string {
	host := addr
	if strings.HasPrefix(addr, ":") {
		host = "localhost" + addr
	}
	return "http://" + host + path
}

// checkHealthy devolve erro se url não responder 200 em até dois segundos:
// tempo de sobra para uma chamada local e curto o bastante para detectar um
// processo travado.
func checkHealthy(url string) error {
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy status %d", resp.StatusCode)
	}
	return nil
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return err
	}
	poolCfg.MaxConns = cfg.WorkerDatabaseMaxConns
	poolCfg.MinConns = cfg.WorkerDatabaseMinConns
	poolCfg.MaxConnLifetime = cfg.WorkerDatabaseMaxConnLifetime
	poolCfg.MaxConnIdleTime = cfg.WorkerDatabaseMaxConnIdleTime
	poolCfg.HealthCheckPeriod = cfg.WorkerDatabaseHealthCheckPeriod
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	metrics.RegisterRuntimeCollectors()
	metrics.Registry.MustRegister(metrics.NewPoolCollector(pool))

	blobStore := s3compat.NewClient(s3compat.Config{
		Endpoint:        cfg.StorageEndpoint,
		AccessKeyID:     cfg.StorageAccessKeyID,
		SecretAccessKey: cfg.StorageSecretAccessKey,
		Region:          cfg.StorageRegion,
		PathStyle:       cfg.StoragePathStyle,
		PublicBaseURL:   cfg.MediaPublicBaseURL,
	})
	ladderConfig := media.LadderConfig{
		Codec: media.VideoCodec(cfg.TranscodeVideoCodec),
		Bitrates: media.LadderBitrates{
			P1080BPS: cfg.Ladder1080pBPS,
			P720BPS:  cfg.Ladder720pBPS,
			P480BPS:  cfg.Ladder480pBPS,
		},
	}
	mediaSvc := media.NewService(media.NewPostgresRepository(pool), blobStore, media.ServiceConfig{
		IngestBucket:           cfg.StorageIngestBucket,
		MediaBucket:            cfg.StorageMediaBucket,
		TranscodeLeaseDuration: 30 * time.Minute,
	})
	if err := os.MkdirAll(cfg.TranscodeScratchDir, 0o755); err != nil {
		return err
	}
	transcodeRunner := NewTranscodeRunner(
		pool, mediaSvc, blobStore,
		transcode.NewProber(cfg.FFprobePath),
		transcode.NewEncoder(cfg.FFmpegPath),
		transcodeRunnerConfig(cfg, ladderConfig),
	)

	metrics.Registry.MustRegister(
		metrics.NewDependencyCollector(map[string]metrics.DependencyCheck{
			"postgres": func(ctx context.Context) bool { return pool.Ping(ctx) == nil },
		}),
	)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		transcodeRunner.Run(ctx)
	}()

	// Limites de tempo do servidor de métricas.
	metricsSrv := &http.Server{
		Addr:              cfg.MetricsAddr,
		Handler:           metrics.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		slog.Info("servidor de métricas iniciado", "addr", cfg.MetricsAddr)
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("servidor de métricas falhou", "error", err)
		}
	}()

	slog.Info("worker iniciado", "env", cfg.Env, "transcode_concurrency", cfg.TranscodeConcurrency)
	runDeletionQueue(ctx, mediaSvc, transcodeRunner.id)
	runDeletionReap(ctx, mediaSvc)
	runMetricsUpdate(ctx, mediaSvc)

	deletionTicker := time.NewTicker(deletionQueueInterval)
	defer deletionTicker.Stop()
	// deletionReapTicker recupera as exclusões que ficaram com um worker que
	// caiu no meio do lote. Usa o mesmo intervalo da fila.
	deletionReapTicker := time.NewTicker(deletionQueueInterval)
	defer deletionReapTicker.Stop()
	metricsTicker := time.NewTicker(metricsUpdateInterval)
	defer metricsTicker.Stop()

loop:
	for {
		select {
		case <-ctx.Done():
			slog.Info("desligando o worker")
			break loop
		case <-deletionTicker.C:
			runDeletionQueue(ctx, mediaSvc, transcodeRunner.id)
		case <-deletionReapTicker.C:
			runDeletionReap(ctx, mediaSvc)
		case <-metricsTicker.C:
			runMetricsUpdate(ctx, mediaSvc)
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		slog.Error("encerrar servidor de métricas", "error", err)
	}

	wg.Wait()
	return nil
}

// transcodeRunnerConfig converte as configurações do ambiente nas do
// TranscodeRunner.
func transcodeRunnerConfig(cfg config.Config, ladderConfig media.LadderConfig) TranscodeRunnerConfig {
	return TranscodeRunnerConfig{
		IngestBucket:         cfg.StorageIngestBucket,
		MediaBucket:          cfg.StorageMediaBucket,
		ScratchDir:           cfg.TranscodeScratchDir,
		Concurrency:          cfg.TranscodeConcurrency,
		MinFreeBytes:         cfg.TranscodeMinFreeBytes,
		LadderConfig:         ladderConfig,
		ShutdownDrainTimeout: cfg.WorkerShutdownDrainTimeout,
	}
}

// runDeletionQueue tenta de novo cada exclusão pendente. As linhas são
// reivindicadas em nome de workerID, então dois workers nunca processam a
// mesma. As falhas de cada item são tratadas em ProcessDeletionQueue; aqui
// só o resultado geral vai para o log.
func runDeletionQueue(ctx context.Context, mediaSvc *media.Service, workerID string) {
	succeeded, failed, err := mediaSvc.ProcessDeletionQueue(ctx, workerID)
	if err != nil {
		slog.ErrorContext(ctx, "processar fila de exclusão", "error", err)
		return
	}
	if succeeded > 0 || failed > 0 {
		slog.InfoContext(ctx, "fila de exclusão processada", "succeeded", succeeded, "failed", failed)
	}
}

// runDeletionReap recupera as exclusões que ficaram com um worker que caiu
// no meio do lote. É o equivalente do reaper de transcodificação.
func runDeletionReap(ctx context.Context, mediaSvc *media.Service) {
	reaped, deadLettered, err := mediaSvc.ReapExpiredMediaDeletionLeases(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "recuperar exclusões com lease vencido", "error", err)
		return
	}
	if reaped > 0 {
		metrics.MediaDeletionFailuresTotal.Add(float64(deadLettered))
		slog.InfoContext(ctx, "exclusões com lease vencido recuperadas", "count", reaped, "dead_lettered", deadLettered)
	}
}

// runMetricsUpdate atualiza os gauges que mostram o estado atual do banco.
// TranscodeDurationSeconds, TranscodeFailuresTotal e TranscodeJobsTotal são
// atualizadas no momento do evento, em transcode_runner.go.
func runMetricsUpdate(ctx context.Context, mediaSvc *media.Service) {
	used, err := mediaSvc.GlobalStorageUsage(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "atualizar métrica de armazenamento", "error", err)
	} else {
		metrics.StorageBytesUsed.Set(float64(used))
	}

	depth, err := mediaSvc.TranscodeQueueDepth(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "atualizar métrica da fila de transcodificação", "error", err)
	} else {
		metrics.TranscodeQueueDepth.Set(float64(depth))
	}

	deletionDepth, err := mediaSvc.MediaDeletionQueueDepth(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "atualizar métrica da fila de exclusão", "error", err)
	} else {
		metrics.MediaDeletionQueueDepth.Set(float64(deletionDepth))
	}
}
