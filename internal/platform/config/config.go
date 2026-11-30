// Package config carrega e valida as variáveis de ambiente WORKER_*. Se
// faltar uma obrigatória, a inicialização falha e informa o nome dela.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

type Config struct {
	Env         string
	DatabaseURL string

	WorkerDatabaseMaxConns          int32
	WorkerDatabaseMinConns          int32
	WorkerDatabaseMaxConnLifetime   time.Duration
	WorkerDatabaseMaxConnIdleTime   time.Duration
	WorkerDatabaseHealthCheckPeriod time.Duration

	StorageEndpoint        string
	StorageAccessKeyID     string
	StorageSecretAccessKey string
	StorageRegion          string
	StoragePathStyle       bool
	StorageIngestBucket    string
	StorageMediaBucket     string
	MediaPublicBaseURL     string

	FFmpegPath            string
	FFprobePath           string
	TranscodeConcurrency  int
	TranscodeScratchDir   string
	TranscodeMinFreeBytes int64

	// TranscodeVideoCodec é "h264" ou "av1" e define os bitrates padrão abaixo.
	TranscodeVideoCodec string

	// Ladder*BPS são os -maxrate do ladder HLS, em bits por segundo.
	Ladder1080pBPS int64
	Ladder720pBPS  int64
	Ladder480pBPS  int64

	// WorkerShutdownDrainTimeout é quanto tempo um job em andamento tem para
	// terminar depois do SIGTERM, antes de voltar para a fila.
	WorkerShutdownDrainTimeout time.Duration

	// MetricsAddr é o endereço onde o worker serve /metrics.
	MetricsAddr string
}

// stringVar liga o nome de uma variável ao campo que Load preenche.
type stringVar struct {
	name     string
	dest     *string
	required bool
	def      string
}

// Load lê e valida a configuração do ambiente.
func Load() (Config, error) {
	cfg := Config{}

	vars := []stringVar{
		{"WORKER_ENV", &cfg.Env, true, ""},
		{"WORKER_DATABASE_URL", &cfg.DatabaseURL, true, ""},
		{"WORKER_STORAGE_ENDPOINT", &cfg.StorageEndpoint, true, ""},
		{"WORKER_STORAGE_ACCESS_KEY_ID", &cfg.StorageAccessKeyID, true, ""},
		{"WORKER_STORAGE_SECRET_ACCESS_KEY", &cfg.StorageSecretAccessKey, true, ""},
		{"WORKER_STORAGE_REGION", &cfg.StorageRegion, false, "us-east-1"},
		{"WORKER_STORAGE_INGEST_BUCKET", &cfg.StorageIngestBucket, true, ""},
		{"WORKER_STORAGE_MEDIA_BUCKET", &cfg.StorageMediaBucket, true, ""},
		{"WORKER_MEDIA_PUBLIC_BASE_URL", &cfg.MediaPublicBaseURL, true, ""},
		// Sem valor definido, o executável é procurado no PATH.
		{"WORKER_FFMPEG_PATH", &cfg.FFmpegPath, false, "ffmpeg"},
		{"WORKER_FFPROBE_PATH", &cfg.FFprobePath, false, "ffprobe"},
		{"WORKER_TRANSCODE_SCRATCH_DIR", &cfg.TranscodeScratchDir, false, "/var/tmp/worker"},
		{"WORKER_TRANSCODE_VIDEO_CODEC", &cfg.TranscodeVideoCodec, false, "h264"},
		{"WORKER_METRICS_ADDR", &cfg.MetricsAddr, false, ":9090"},
	}

	for _, v := range vars {
		val, ok := os.LookupEnv(v.name)
		if !ok || val == "" {
			if v.required {
				return Config{}, fmt.Errorf("missing required environment variable: %s", v.name)
			}
			val = v.def
		}
		*v.dest = val
	}

	if err := loadPoolTuning("WORKER_DATABASE", &cfg.WorkerDatabaseMaxConns, &cfg.WorkerDatabaseMinConns,
		&cfg.WorkerDatabaseMaxConnLifetime, &cfg.WorkerDatabaseMaxConnIdleTime, &cfg.WorkerDatabaseHealthCheckPeriod); err != nil {
		return Config{}, err
	}

	pathStyle, err := boolEnv("WORKER_STORAGE_PATH_STYLE", true)
	if err != nil {
		return Config{}, err
	}
	cfg.StoragePathStyle = pathStyle

	transcodeConcurrency, err := intEnv("WORKER_TRANSCODE_CONCURRENCY", 2)
	if err != nil {
		return Config{}, err
	}
	cfg.TranscodeConcurrency = transcodeConcurrency

	transcodeMinFreeBytes, err := int64Env("WORKER_TRANSCODE_MIN_FREE_BYTES", 2*1024*1024*1024)
	if err != nil {
		return Config{}, err
	}
	cfg.TranscodeMinFreeBytes = transcodeMinFreeBytes

	shutdownDrainTimeout, err := durationEnv("WORKER_SHUTDOWN_DRAIN_TIMEOUT", 10*time.Minute)
	if err != nil {
		return Config{}, err
	}
	cfg.WorkerShutdownDrainTimeout = shutdownDrainTimeout

	// O codec define os bitrates padrão do ladder. Os do AV1 são menores: esse é
	// o ganho em troca da menor compatibilidade. Um valor desconhecido impede a
	// inicialização, em vez de virar h264 sem aviso.
	var defaultLadder1080BPS, defaultLadder720BPS, defaultLadder480BPS int64
	switch cfg.TranscodeVideoCodec {
	case "h264":
		defaultLadder1080BPS, defaultLadder720BPS, defaultLadder480BPS = 6_000_000, 3_000_000, 1_500_000
	case "av1":
		defaultLadder1080BPS, defaultLadder720BPS, defaultLadder480BPS = 4_000_000, 2_000_000, 1_000_000
	default:
		return Config{}, fmt.Errorf("invalid value for WORKER_TRANSCODE_VIDEO_CODEC: %q (must be h264 or av1)", cfg.TranscodeVideoCodec)
	}

	ladder1080pBPS, err := int64Env("WORKER_LADDER_1080P_BPS", defaultLadder1080BPS)
	if err != nil {
		return Config{}, err
	}
	cfg.Ladder1080pBPS = ladder1080pBPS

	ladder720pBPS, err := int64Env("WORKER_LADDER_720P_BPS", defaultLadder720BPS)
	if err != nil {
		return Config{}, err
	}
	cfg.Ladder720pBPS = ladder720pBPS

	ladder480pBPS, err := int64Env("WORKER_LADDER_480P_BPS", defaultLadder480BPS)
	if err != nil {
		return Config{}, err
	}
	cfg.Ladder480pBPS = ladder480pBPS

	return cfg, nil
}

func intEnv(name string, def int) (int, error) {
	val, ok := os.LookupEnv(name)
	if !ok || val == "" {
		return def, nil
	}
	n, err := strconv.Atoi(val)
	if err != nil {
		return 0, fmt.Errorf("invalid value for %s: %w", name, err)
	}
	return n, nil
}

func int64Env(name string, def int64) (int64, error) {
	val, ok := os.LookupEnv(name)
	if !ok || val == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid value for %s: %w", name, err)
	}
	return n, nil
}

func durationEnv(name string, def time.Duration) (time.Duration, error) {
	val, ok := os.LookupEnv(name)
	if !ok || val == "" {
		return def, nil
	}
	d, err := time.ParseDuration(val)
	if err != nil {
		return 0, fmt.Errorf("invalid value for %s: %w", name, err)
	}
	return d, nil
}

func boolEnv(name string, def bool) (bool, error) {
	val, ok := os.LookupEnv(name)
	if !ok || val == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(val)
	if err != nil {
		return false, fmt.Errorf("invalid value for %s: %w", name, err)
	}
	return b, nil
}

// loadPoolTuning lê as cinco opções do pool de conexões que começam com
// prefix (por exemplo, "WORKER_DATABASE"). Os padrões são os do próprio
// pgxpool, exceto MaxConns, que aqui é 20.
func loadPoolTuning(prefix string, maxConns, minConns *int32, maxConnLifetime, maxConnIdleTime, healthCheckPeriod *time.Duration) error {
	mc, err := intEnv(prefix+"_MAX_CONNS", 20)
	if err != nil {
		return err
	}
	*maxConns = int32(mc)

	mnc, err := intEnv(prefix+"_MIN_CONNS", 0)
	if err != nil {
		return err
	}
	*minConns = int32(mnc)

	lifetime, err := durationEnv(prefix+"_MAX_CONN_LIFETIME", time.Hour)
	if err != nil {
		return err
	}
	*maxConnLifetime = lifetime

	idleTime, err := durationEnv(prefix+"_MAX_CONN_IDLE_TIME", 30*time.Minute)
	if err != nil {
		return err
	}
	*maxConnIdleTime = idleTime

	healthCheck, err := durationEnv(prefix+"_HEALTH_CHECK_PERIOD", time.Minute)
	if err != nil {
		return err
	}
	*healthCheckPeriod = healthCheck

	return nil
}
