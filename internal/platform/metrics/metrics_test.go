package metrics_test

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/metrics"
)

func TestHandler_ServesRegisteredSeries(t *testing.T) {
	t.Parallel()

	metrics.StorageBytesUsed.Set(42)
	metrics.TranscodeQueueDepth.Set(3)
	metrics.TranscodeDurationSeconds.Observe(12.5)
	metrics.TranscodeFailuresTotal.WithLabelValues("boom").Inc()
	metrics.TranscodeJobsTotal.WithLabelValues("success").Inc()

	req := httptest.NewRequest("GET", "/metrics", nil)
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, req)

	require.Equal(t, 200, rec.Code)
	body, err := io.ReadAll(rec.Body)
	require.NoError(t, err)

	for _, name := range []string{
		"worker_storage_bytes_used",
		"worker_transcode_queue_depth",
		"worker_transcode_duration_seconds",
		"worker_transcode_failures_total",
		"worker_transcode_jobs_total",
	} {
		require.Contains(t, string(body), name)
	}
}
