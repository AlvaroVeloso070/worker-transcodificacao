package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// dependencyCheckTimeout limita cada verificação. Elas rodam em paralelo,
// então uma coleta espera no máximo esse tempo, bem abaixo do limite padrão
// do Prometheus (10s), mesmo com todas as dependências travadas.
const dependencyCheckTimeout = 2 * time.Second

// DependencyCheck informa se uma dependência está respondendo. Precisa
// respeitar ctx, cancelado depois de dependencyCheckTimeout.
type DependencyCheck func(ctx context.Context) bool

// dependencyCollector faz todas as verificações a cada coleta. Assim, o
// resultado nunca é mais antigo que a coleta e não exige uma goroutine
// própria.
type dependencyCollector struct {
	checks map[string]DependencyCheck

	up       *prometheus.Desc
	duration *prometheus.Desc
}

// NewDependencyCollector expõe worker_dependency_up{dependency} (1 ou 0) e
// worker_dependency_check_duration_seconds{dependency}, como cada réplica
// vê suas dependências. Um valor único para todas esconderia o caso de só
// uma réplica ter perdido a conexão.
//
// Só deve incluir verificações leves. O storage fica de fora porque cada
// coleta geraria uma requisição, que pode ser cobrada.
func NewDependencyCollector(checks map[string]DependencyCheck) prometheus.Collector {
	return &dependencyCollector{
		checks: checks,
		up: prometheus.NewDesc("worker_dependency_up",
			"1 if the dependency answered this replica's check during the scrape, 0 otherwise.",
			[]string{"dependency"}, nil),
		duration: prometheus.NewDesc("worker_dependency_check_duration_seconds",
			"How long this replica's check of the dependency took during the scrape.",
			[]string{"dependency"}, nil),
	}
}

func (c *dependencyCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.up
	ch <- c.duration
}

func (c *dependencyCollector) Collect(ch chan<- prometheus.Metric) {
	var wg sync.WaitGroup
	for name, check := range c.checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), dependencyCheckTimeout)
			defer cancel()

			start := time.Now()
			ok := check(ctx) && ctx.Err() == nil
			elapsed := time.Since(start)

			up := 0.0
			if ok {
				up = 1
			}
			ch <- prometheus.MustNewConstMetric(c.up, prometheus.GaugeValue, up, name)
			ch <- prometheus.MustNewConstMetric(c.duration, prometheus.GaugeValue, elapsed.Seconds(), name)
		}()
	}
	wg.Wait()
}
