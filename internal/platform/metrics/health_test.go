package metrics_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/metrics"
)

func TestDependencyCollector_ReportsEachCheck(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	reg.MustRegister(metrics.NewDependencyCollector(map[string]metrics.DependencyCheck{
		"postgres": func(context.Context) bool { return true },
		"redis":    func(context.Context) bool { return false },
	}))

	expected := `
# HELP worker_dependency_up 1 if the dependency answered this replica's check during the scrape, 0 otherwise.
# TYPE worker_dependency_up gauge
worker_dependency_up{dependency="postgres"} 1
worker_dependency_up{dependency="redis"} 0
`
	require.NoError(t, testutil.GatherAndCompare(reg, strings.NewReader(expected), "worker_dependency_up"))

	count, err := testutil.GatherAndCount(reg, "worker_dependency_check_duration_seconds")
	require.NoError(t, err)
	require.Equal(t, 2, count)
}

func TestDependencyCollector_HangingCheckCountsAsDownWithinTheTimeout(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	reg.MustRegister(metrics.NewDependencyCollector(map[string]metrics.DependencyCheck{
		// Simula uma dependência que aceitou a conexão e nunca respondeu: a
		// verificação só termina quando o contexto é cancelado.
		"nats": func(ctx context.Context) bool {
			<-ctx.Done()
			return true
		},
	}))

	start := time.Now()
	expected := `
# HELP worker_dependency_up 1 if the dependency answered this replica's check during the scrape, 0 otherwise.
# TYPE worker_dependency_up gauge
worker_dependency_up{dependency="nats"} 0
`
	require.NoError(t, testutil.GatherAndCompare(reg, strings.NewReader(expected), "worker_dependency_up"))
	require.Less(t, time.Since(start), 5*time.Second, "the scrape must not wait past the check timeout")
}
