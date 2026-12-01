package media

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Repository é declarada pelo domínio, que é quem a usa.
type Repository interface {
	// Get devolve a mídia do clipe, ou ErrNotFound se ele não existir ou não
	// tiver mídia.
	Get(ctx context.Context, clipID uuid.UUID) (Asset, error)
	// SumReadyBytes soma os bytes de todas as mídias `ready`.
	SumReadyBytes(ctx context.Context) (int64, error)
	// ClaimTranscodeJob reivindica de forma atômica (FOR UPDATE SKIP LOCKED)
	// um job da fila que já possa ser executado. Passa o job para running em
	// nome de workerID, com lease de leaseDuration, e a mídia para
	// transcoding, na mesma transação. Devolve ErrNoTranscodeJobAvailable se
	// não houver nenhum.
	ClaimTranscodeJob(ctx context.Context, workerID string, leaseDuration time.Duration) (TranscodeJob, error)
	// HeartbeatTranscodeJob renova o lease de jobID, desde que ele ainda seja
	// de workerID.
	HeartbeatTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID string, leaseDuration time.Duration) error
	// RecordTranscodeProgress grava o progresso do job, de 0 a 100. Quem
	// chama limita a frequência. Devolve ErrTranscodeJobNotFound se o lease
	// não for mais de workerID, como HeartbeatTranscodeJob.
	RecordTranscodeProgress(ctx context.Context, jobID uuid.UUID, workerID string, progress int32) error
	// CompleteTranscodeJob conclui o job, grava o resultado em media_assets e
	// media_renditions e publica o clipe, na mesma transação. Devolve
	// ErrTranscodeJobNotFound se o lease não for mais de workerID.
	CompleteTranscodeJob(ctx context.Context, jobID, clipID uuid.UUID, workerID string, result TranscodeResult) error
	// FailTranscodeJob registra uma tentativa que falhou. Abaixo de
	// maxTranscodeAttempts, devolve o job à fila com um intervalo maior
	// (nextRunAfter) e a mídia para queued (terminal=false). No limite, job,
	// mídia e clipe passam para 'failed', e message é o erro mostrado ao
	// usuário (terminal=true). Com terminal, o worker não precisa consultar
	// o banco de novo. Devolve ErrTranscodeJobNotFound, sem mudar nada, se o
	// job não estiver mais em execução em nome de workerID.
	FailTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID, message string) (terminal bool, err error)
	// ReleaseTranscodeJob devolve à fila um job em andamento sem contar uma
	// tentativa, no desligamento do worker, e a mídia volta para queued.
	// Devolve ErrTranscodeJobNotFound se o lease não for mais de workerID.
	ReleaseTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID string) error
	// ReapExpiredTranscodeLeases registra uma tentativa que falhou, com a
	// mesma regra de FailTranscodeJob, em cada job em execução com lease
	// vencido. Assim, um job que sempre derruba o worker acaba em 'failed'.
	// reaped conta todos os jobs tratados; deadLettered, só os que falharam
	// de vez.
	ReapExpiredTranscodeLeases(ctx context.Context) (reaped, deadLettered int, err error)
	// CountQueuedTranscodeJobs alimenta worker_transcode_queue_depth.
	CountQueuedTranscodeJobs(ctx context.Context) (int64, error)
	// EnqueueDeletion grava o pedido de remoção de um prefixo do storage. Por
	// estar no banco, ele sobrevive a uma queda do worker.
	EnqueueDeletion(ctx context.Context, clipID uuid.UUID, bucket, prefix string) (Deletion, error)
	// ClaimDueDeletions reivindica de forma atômica (FOR UPDATE SKIP LOCKED)
	// até limit exclusões cujo RunAfter já passou. Passa cada uma para
	// running em nome de workerID, com lease de leaseDuration. Dois workers
	// nunca pegam a mesma linha.
	ClaimDueDeletions(ctx context.Context, workerID string, leaseDuration time.Duration, limit int32) ([]Deletion, error)
	// CompleteDeletion apaga a linha: não estar mais na tabela é o registro
	// de que a exclusão terminou.
	CompleteDeletion(ctx context.Context, id uuid.UUID) error
	// FailDeletion registra uma tentativa que falhou e devolve a exclusão à
	// fila com um intervalo maior (nextDeletionRunAfter), sem dono. Nunca é
	// definitiva, porque um arquivo que sobra continua ocupando espaço. Só
	// ReapExpiredMediaDeletionLeases pode levar uma linha a 'failed'.
	FailDeletion(ctx context.Context, id uuid.UUID, message string) error
	// ReapExpiredMediaDeletionLeases conta um lease vencido em cada exclusão
	// em execução cujo lease venceu, recuperando as de um worker que caiu no
	// meio do lote. Essa contagem é separada da de FailDeletion. Abaixo de
	// maxDeletionReapAttempts, a exclusão volta para a fila; no limite, passa
	// para 'failed'. reaped conta todas as linhas tratadas; deadLettered, só
	// as que falharam de vez.
	ReapExpiredMediaDeletionLeases(ctx context.Context) (reaped, deadLettered int, err error)
	// CountPendingMediaDeletions alimenta worker_media_deletion_queue_depth
	// com as exclusões na fila ou em execução.
	CountPendingMediaDeletions(ctx context.Context) (int64, error)
}
