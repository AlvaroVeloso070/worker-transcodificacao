package metrics_test

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/metrics"
	dbtestutil "github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

func TestPoolCollector_ExposesTheFiveSeries(t *testing.T) {
	pool := dbtestutil.NewDB(t)
	// Usa ao menos uma conexão, para que os valores não sejam todos zero. Só
	// com zeros, o teste não perceberia se o coletor lesse o pool errado.
	require.NoError(t, pool.Ping(context.Background()))

	// Usa um registro próprio: registrar outro coletor igual em
	// metrics.Registry causaria um panic.
	reg := prometheus.NewRegistry()
	reg.MustRegister(metrics.NewPoolCollector(pool))

	for _, name := range []string{
		"worker_db_pool_acquired_conns",
		"worker_db_pool_idle_conns",
		"worker_db_pool_total_conns",
		"worker_db_pool_max_conns",
		"worker_db_pool_acquire_duration_seconds_total",
	} {
		count, err := testutil.GatherAndCount(reg, name)
		require.NoError(t, err)
		require.Equalf(t, 1, count, "expected exactly one series named %s", name)
	}
}
