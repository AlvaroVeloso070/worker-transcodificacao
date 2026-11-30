// Package metrics expõe as métricas do worker para o Prometheus. Usa um
// registro próprio, e não o global, para evitar registros duplicados.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry é o registro de todas as métricas deste pacote.
var Registry = prometheus.NewRegistry()

var (
	// StorageBytesUsed é worker_storage_bytes_used: o total publicado.
	StorageBytesUsed = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "worker_storage_bytes_used",
		Help: "Total bytes of ready hosted-clip media currently stored.",
	})
	// TranscodeQueueDepth é worker_transcode_queue_depth: os jobs na fila.
	TranscodeQueueDepth = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "worker_transcode_queue_depth",
		Help: "Number of transcode_jobs rows currently queued, waiting for a worker slot.",
	})
	// TranscodeDurationSeconds é worker_transcode_duration_seconds: o tempo
	// de cada job concluído com sucesso.
	TranscodeDurationSeconds = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "worker_transcode_duration_seconds",
		Help:    "Wall-clock time from claiming a transcode job to publishing its output, by pipeline.",
		Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 1200},
	})
	// TranscodeFailuresTotal é worker_transcode_failures_total. O rótulo
	// reason só recebe as mensagens fixas mostradas ao usuário, então o
	// número de séries é limitado.
	TranscodeFailuresTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worker_transcode_failures_total",
		Help: "Failed transcode attempts, by user-facing failure reason.",
	}, []string{"reason"})
	// TranscodeJobsTotal é worker_transcode_jobs_total: os jobs que chegaram
	// ao fim, com sucesso ou falha definitiva. Uma volta para a fila não
	// conta.
	TranscodeJobsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "worker_transcode_jobs_total",
		Help: "Transcode jobs reaching a terminal state, by pipeline and outcome (success/failure).",
	}, []string{"outcome"})
	// TranscodeJobsReapedTotal é worker_transcode_jobs_reaped_total: os jobs
	// recuperados pelo reaper, tenham voltado para a fila ou falhado de vez.
	TranscodeJobsReapedTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "worker_transcode_jobs_reaped_total",
		Help: "Transcode jobs recovered by the lease reaper after their worker stopped heartbeating.",
	})
	// TranscodeJobsDeadLetteredTotal é
	// worker_transcode_jobs_dead_lettered_total: entre os recuperados, os que
	// chegaram a maxTranscodeAttempts e passaram para 'failed'.
	TranscodeJobsDeadLetteredTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "worker_transcode_jobs_dead_lettered_total",
		Help: "Transcode jobs the lease reaper moved to failed after exhausting all attempts.",
	})
	// MediaDeletionQueueDepth é worker_media_deletion_queue_depth: as
	// exclusões na fila ou em execução.
	MediaDeletionQueueDepth = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "worker_media_deletion_queue_depth",
		Help: "Number of media_deletions rows not yet completed (queued or running).",
	})
	// MediaDeletionFailuresTotal é worker_media_deletion_failures_total: as
	// exclusões que o reaper passou para 'failed'. As falhas comuns de
	// DeletePrefix não entram, porque são repetidas para sempre
	// (deletion.go).
	MediaDeletionFailuresTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "worker_media_deletion_failures_total",
		Help: "media_deletions rows the lease reaper moved to failed after exhausting the crash-loop ceiling.",
	})
)

func init() {
	Registry.MustRegister(
		StorageBytesUsed,
		TranscodeQueueDepth,
		TranscodeDurationSeconds,
		TranscodeFailuresTotal,
		TranscodeJobsTotal,
		TranscodeJobsReapedTotal,
		TranscodeJobsDeadLetteredTotal,
		MediaDeletionQueueDepth,
		MediaDeletionFailuresTotal,
	)
}

// RegisterRuntimeCollectors adiciona as métricas padrão do Go e do processo
// (memória, GC, goroutines, arquivos abertos etc.). O worker a chama uma
// vez, ao iniciar. Fica fora de init() para não afetar os testes que
// importam este pacote.
func RegisterRuntimeCollectors() {
	Registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
}

// Handler serve as métricas no formato do Prometheus, em /metrics.
func Handler() http.Handler {
	return promhttp.HandlerFor(Registry, promhttp.HandlerOpts{})
}
