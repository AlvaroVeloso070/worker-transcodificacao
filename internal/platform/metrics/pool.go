package metrics

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// poolCollector lê pgxpool.Stat() a cada coleta, então o valor é sempre
// atual e não exige uma goroutine própria.
type poolCollector struct {
	pool *pgxpool.Pool

	acquiredConns          *prometheus.Desc
	idleConns              *prometheus.Desc
	totalConns             *prometheus.Desc
	maxConns               *prometheus.Desc
	acquireDurationSeconds *prometheus.Desc
}

// NewPoolCollector expõe worker_db_pool_*: as conexões em uso, livres, totais
// e o máximo, além do tempo acumulado de espera por uma conexão. Deve ser
// registrado uma vez por processo.
func NewPoolCollector(pool *pgxpool.Pool) prometheus.Collector {
	return &poolCollector{
		pool: pool,
		acquiredConns: prometheus.NewDesc("worker_db_pool_acquired_conns",
			"Connections currently checked out of the pgx pool.", nil, nil),
		idleConns: prometheus.NewDesc("worker_db_pool_idle_conns",
			"Connections in the pgx pool that are idle, ready to be acquired.", nil, nil),
		totalConns: prometheus.NewDesc("worker_db_pool_total_conns",
			"Total connections currently open in the pgx pool (acquired + idle).", nil, nil),
		maxConns: prometheus.NewDesc("worker_db_pool_max_conns",
			"The pgx pool's configured MaxConns.", nil, nil),
		acquireDurationSeconds: prometheus.NewDesc("worker_db_pool_acquire_duration_seconds_total",
			"Cumulative time every Acquire call has spent waiting for a connection, since pool start.", nil, nil),
	}
}

func (c *poolCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.acquiredConns
	ch <- c.idleConns
	ch <- c.totalConns
	ch <- c.maxConns
	ch <- c.acquireDurationSeconds
}

func (c *poolCollector) Collect(ch chan<- prometheus.Metric) {
	stat := c.pool.Stat()
	ch <- prometheus.MustNewConstMetric(c.acquiredConns, prometheus.GaugeValue, float64(stat.AcquiredConns()))
	ch <- prometheus.MustNewConstMetric(c.idleConns, prometheus.GaugeValue, float64(stat.IdleConns()))
	ch <- prometheus.MustNewConstMetric(c.totalConns, prometheus.GaugeValue, float64(stat.TotalConns()))
	ch <- prometheus.MustNewConstMetric(c.maxConns, prometheus.GaugeValue, float64(stat.MaxConns()))
	ch <- prometheus.MustNewConstMetric(c.acquireDurationSeconds, prometheus.CounterValue, stat.AcquireDuration().Seconds())
}
