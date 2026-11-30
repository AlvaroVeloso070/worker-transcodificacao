package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/config"
)

func TestHealthcheckURL_PrefixesBareAddrWithLocalhost(t *testing.T) {
	require.Equal(t, "http://localhost:9090/metrics", healthcheckURL(":9090", "/metrics"))
}

func TestHealthcheckURL_KeepsExplicitHost(t *testing.T) {
	require.Equal(t, "http://worker:9090/metrics", healthcheckURL("worker:9090", "/metrics"))
}

func TestCheckHealthy_OKStatusIsHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	require.NoError(t, checkHealthy(srv.URL))
}

func TestCheckHealthy_NonOKStatusIsUnhealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	require.Error(t, checkHealthy(srv.URL))
}

func TestCheckHealthy_UnreachableServerIsUnhealthy(t *testing.T) {
	require.Error(t, checkHealthy("http://127.0.0.1:1/metrics"))
}

// Cada campo tem um valor diferente, para o teste falhar se dois forem
// trocados. Trocar os buckets, por exemplo, compila, mas publicaria o
// resultado no bucket de entrada.
func TestTranscodeRunnerConfig_MapsEveryField(t *testing.T) {
	ladder := media.LadderConfig{
		Codec:    media.CodecAV1,
		Bitrates: media.LadderBitrates{P1080BPS: 3, P720BPS: 2, P480BPS: 1},
	}

	got := transcodeRunnerConfig(config.Config{
		StorageIngestBucket:        "entrada",
		StorageMediaBucket:         "midia",
		TranscodeScratchDir:        "/tmp/jobs",
		TranscodeConcurrency:       4,
		TranscodeMinFreeBytes:      5,
		WorkerShutdownDrainTimeout: 6 * time.Second,
	}, ladder)

	require.Equal(t, TranscodeRunnerConfig{
		IngestBucket:         "entrada",
		MediaBucket:          "midia",
		ScratchDir:           "/tmp/jobs",
		Concurrency:          4,
		MinFreeBytes:         5,
		LadderConfig:         ladder,
		ShutdownDrainTimeout: 6 * time.Second,
	}, got)
}
