package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func setRequiredEnv(t *testing.T) {
	t.Helper()
	required := map[string]string{
		"WORKER_ENV":                       "development",
		"WORKER_DATABASE_URL":              "postgres://user:pass@localhost:5432/worker?sslmode=disable",
		"WORKER_STORAGE_ENDPOINT":          "http://localhost:9000",
		"WORKER_STORAGE_ACCESS_KEY_ID":     "rustfsadmin",
		"WORKER_STORAGE_SECRET_ACCESS_KEY": "rustfsadmin",
		"WORKER_STORAGE_INGEST_BUCKET":     "ingest",
		"WORKER_STORAGE_MEDIA_BUCKET":      "media",
		"WORKER_MEDIA_PUBLIC_BASE_URL":     "http://localhost:9000",
	}
	for k, v := range required {
		t.Setenv(k, v)
	}
}

func TestLoad_SucceedsWithAllRequiredVars(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()

	require.NoError(t, err)
	require.Equal(t, "development", cfg.Env)
}

// Os padrões do pool são os do próprio pgxpool, exceto MaxConns, que aqui é
// 20.
func TestLoad_PoolTuningDefaultsMatchPgxpoolOwnDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()

	require.NoError(t, err)

	require.Equal(t, int32(20), cfg.WorkerDatabaseMaxConns)
	require.Equal(t, int32(0), cfg.WorkerDatabaseMinConns)
	require.Equal(t, time.Hour, cfg.WorkerDatabaseMaxConnLifetime)
	require.Equal(t, 30*time.Minute, cfg.WorkerDatabaseMaxConnIdleTime)
	require.Equal(t, time.Minute, cfg.WorkerDatabaseHealthCheckPeriod)
}

func TestLoad_FailsOnInvalidDurationOverride(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_DATABASE_MAX_CONN_LIFETIME", "not-a-duration")

	_, err := Load()

	require.ErrorContains(t, err, "WORKER_DATABASE_MAX_CONN_LIFETIME")
}

func TestLoad_FailsNamingMissingVariable(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_DATABASE_URL", "")

	_, err := Load()

	require.ErrorContains(t, err, "WORKER_DATABASE_URL")
}

func TestLoad_FailsOnInvalidIntOverride(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_DATABASE_MAX_CONNS", "not-a-number")

	_, err := Load()

	require.ErrorContains(t, err, "WORKER_DATABASE_MAX_CONNS")
}

func TestLoad_OverridesDefaults(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_METRICS_ADDR", ":9191")
	t.Setenv("WORKER_TRANSCODE_MIN_FREE_BYTES", "1048576")

	cfg, err := Load()

	require.NoError(t, err)
	require.Equal(t, ":9191", cfg.MetricsAddr)
	require.Equal(t, int64(1048576), cfg.TranscodeMinFreeBytes)
}

func TestLoad_StorageDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()

	require.NoError(t, err)
	require.True(t, cfg.StoragePathStyle, "RustFS/MinIO-style path addressing defaults on")
	require.Equal(t, "us-east-1", cfg.StorageRegion)
}

func TestLoad_TranscodeDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()

	require.NoError(t, err)
	require.Equal(t, "ffmpeg", cfg.FFmpegPath, "resolved via PATH by default")
	require.Equal(t, "ffprobe", cfg.FFprobePath)
	require.Equal(t, 2, cfg.TranscodeConcurrency)
	require.Equal(t, "/var/tmp/worker", cfg.TranscodeScratchDir)
	require.EqualValues(t, 2*1024*1024*1024, cfg.TranscodeMinFreeBytes)
	require.Equal(t, ":9090", cfg.MetricsAddr)
}

func TestLoad_LadderBitrateDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()

	require.NoError(t, err)
	require.EqualValues(t, 6_000_000, cfg.Ladder1080pBPS)
	require.EqualValues(t, 3_000_000, cfg.Ladder720pBPS)
	require.EqualValues(t, 1_500_000, cfg.Ladder480pBPS)
}

func TestLoad_TranscodeVideoCodecDefaultsToH264(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()

	require.NoError(t, err)
	require.Equal(t, "h264", cfg.TranscodeVideoCodec)
}

func TestLoad_TranscodeVideoCodecRejectsUnknownValue(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_TRANSCODE_VIDEO_CODEC", "vp9")

	_, err := Load()

	require.ErrorContains(t, err, "WORKER_TRANSCODE_VIDEO_CODEC")
}

// O AV1 precisa usar os próprios bitrates padrão, e não os do H.264.
func TestLoad_AV1CodecPicksAV1LadderDefaults(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_TRANSCODE_VIDEO_CODEC", "av1")

	cfg, err := Load()

	require.NoError(t, err)
	require.Equal(t, "av1", cfg.TranscodeVideoCodec)
	require.EqualValues(t, 4_000_000, cfg.Ladder1080pBPS)
	require.EqualValues(t, 2_000_000, cfg.Ladder720pBPS)
	require.EqualValues(t, 1_000_000, cfg.Ladder480pBPS)
}

// Um bitrate definido na configuração vale mais que o padrão do codec.
func TestLoad_ExplicitLadderBitrateOverridesCodecDefault(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_TRANSCODE_VIDEO_CODEC", "av1")
	t.Setenv("WORKER_LADDER_1080P_BPS", "9000000")

	cfg, err := Load()

	require.NoError(t, err)
	require.EqualValues(t, 9_000_000, cfg.Ladder1080pBPS, "explicit override must win over the av1 default")
	require.EqualValues(t, 2_000_000, cfg.Ladder720pBPS, "unset vars still fall back to the av1 default")
}

func TestLoad_LadderBitrateOverride(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_LADDER_1080P_BPS", "100000")
	t.Setenv("WORKER_LADDER_720P_BPS", "50000")
	t.Setenv("WORKER_LADDER_480P_BPS", "25000")

	cfg, err := Load()

	require.NoError(t, err)
	require.EqualValues(t, 100000, cfg.Ladder1080pBPS)
	require.EqualValues(t, 50000, cfg.Ladder720pBPS)
	require.EqualValues(t, 25000, cfg.Ladder480pBPS)
}

func TestLoad_StoragePathStyleOverride(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_STORAGE_PATH_STYLE", "false")

	cfg, err := Load()

	require.NoError(t, err)
	require.False(t, cfg.StoragePathStyle)
}

func TestLoad_FailsOnInvalidBoolOverride(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("WORKER_STORAGE_PATH_STYLE", "not-a-bool")

	_, err := Load()

	require.ErrorContains(t, err, "WORKER_STORAGE_PATH_STYLE")
}
