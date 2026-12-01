package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ServiceConfig reúne as configurações de Service.
type ServiceConfig struct {
	// IngestBucket guarda o original até a transcodificação
	// (`ingest/{id}/source.{ext}`).
	IngestBucket string
	// MediaBucket guarda a mídia publicada (`clips/{clipId}/...`).
	MediaBucket string
	// TranscodeLeaseDuration é por quanto tempo um job reivindicado fica com
	// o worker sem heartbeat, antes de o reaper considerá-lo abandonado.
	TranscodeLeaseDuration time.Duration
}

// Service reúne os casos de uso da mídia: consulta, ciclo de vida dos jobs
// de transcodificação e fila de exclusão.
type Service struct {
	repo   Repository
	blobs  BlobStore
	config ServiceConfig
}

// NewService cria um Service que usa repo e blobs.
func NewService(repo Repository, blobs BlobStore, config ServiceConfig) *Service {
	return &Service{repo: repo, blobs: blobs, config: config}
}

// Get devolve a mídia do clipe, com as chaves do storage convertidas em
// URLs públicas.
func (s *Service) Get(ctx context.Context, clipID uuid.UUID) (Asset, error) {
	a, err := s.repo.Get(ctx, clipID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Asset{}, err
		}
		return Asset{}, fmt.Errorf("get media asset: %w", err)
	}
	return s.resolveURLs(a), nil
}

// resolveURLs converte em URL pública cada chave preenchida. Uma chave nula
// continua com URL nula, então uma mídia incompleta não aponta para nada.
func (s *Service) resolveURLs(a Asset) Asset {
	if a.HLSMasterKey != nil {
		url := s.blobs.PublicURL(s.config.MediaBucket, *a.HLSMasterKey)
		a.HLSMasterURL = &url
	}
	if a.MezzanineKey != nil {
		url := s.blobs.PublicURL(s.config.MediaBucket, *a.MezzanineKey)
		a.MezzanineURL = &url
	}
	if a.PosterKey != nil {
		url := s.blobs.PublicURL(s.config.MediaBucket, *a.PosterKey)
		a.PosterURL = &url
	}
	for i := range a.Renditions {
		a.Renditions[i].PlaylistURL = s.blobs.PublicURL(s.config.MediaBucket, a.Renditions[i].PlaylistKey)
	}
	return a
}

// ClaimTranscodeJob reivindica para workerID um job que esteja na fila e
// possa ser executado. Devolve ErrNoTranscodeJobAvailable se não houver.
func (s *Service) ClaimTranscodeJob(ctx context.Context, workerID string) (TranscodeJob, error) {
	job, err := s.repo.ClaimTranscodeJob(ctx, workerID, s.config.TranscodeLeaseDuration)
	if err != nil {
		if errors.Is(err, ErrNoTranscodeJobAvailable) {
			return TranscodeJob{}, err
		}
		return TranscodeJob{}, fmt.Errorf("claim transcode job: %w", err)
	}
	return job, nil
}

// HeartbeatTranscodeJob renova o lease de jobID. O worker a chama a cada 60s
// enquanto o job está em andamento.
func (s *Service) HeartbeatTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID string) error {
	if err := s.repo.HeartbeatTranscodeJob(ctx, jobID, workerID, s.config.TranscodeLeaseDuration); err != nil {
		if errors.Is(err, ErrTranscodeJobNotFound) {
			return err
		}
		return fmt.Errorf("heartbeat transcode job %s: %w", jobID, err)
	}
	return nil
}

// RecordTranscodeProgress grava o progresso de jobID. Quem chama limita a
// frequência. workerID ainda precisa ter o lease: um worker que perdeu o job
// não pode sobrescrever o progresso do novo dono.
func (s *Service) RecordTranscodeProgress(ctx context.Context, jobID uuid.UUID, workerID string, progress int32) error {
	if err := s.repo.RecordTranscodeProgress(ctx, jobID, workerID, progress); err != nil {
		if errors.Is(err, ErrTranscodeJobNotFound) {
			return err
		}
		return fmt.Errorf("record transcode progress %s: %w", jobID, err)
	}
	return nil
}

// CompleteTranscodeJob conclui jobID, grava o resultado em media_assets e
// media_renditions e publica o clipe, numa única transação. workerID ainda
// precisa ter o lease, pelo mesmo motivo de RecordTranscodeProgress.
func (s *Service) CompleteTranscodeJob(ctx context.Context, jobID, clipID uuid.UUID, workerID string, result TranscodeResult) error {
	if err := s.repo.CompleteTranscodeJob(ctx, jobID, clipID, workerID, result); err != nil {
		if errors.Is(err, ErrTranscodeJobNotFound) {
			return err
		}
		return fmt.Errorf("complete transcode job %s: %w", jobID, err)
	}
	return nil
}

// FailTranscodeJob registra em jobID uma tentativa que falhou. Abaixo do
// limite, o job volta para a fila com um intervalo maior (terminal=false).
// No limite, a falha é definitiva, e a mídia e o clipe passam para failed.
// workerID ainda precisa ter o lease, pelo mesmo motivo de
// RecordTranscodeProgress.
func (s *Service) FailTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID, message string) (bool, error) {
	terminal, err := s.repo.FailTranscodeJob(ctx, jobID, workerID, message)
	if err != nil {
		if errors.Is(err, ErrTranscodeJobNotFound) {
			return false, err
		}
		return false, fmt.Errorf("fail transcode job %s: %w", jobID, err)
	}
	return terminal, nil
}

// ReleaseTranscodeJob devolve jobID à fila sem contar uma tentativa, usada
// no desligamento do worker. workerID ainda precisa ter o lease: sem isso,
// um worker que já perdeu o job poderia devolver à fila o job de outro.
func (s *Service) ReleaseTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID string) error {
	if err := s.repo.ReleaseTranscodeJob(ctx, jobID, workerID); err != nil {
		if errors.Is(err, ErrTranscodeJobNotFound) {
			return err
		}
		return fmt.Errorf("release transcode job %s: %w", jobID, err)
	}
	return nil
}

// ReapExpiredTranscodeLeases registra uma tentativa que falhou em cada job
// em execução com lease vencido. É o que recupera jobs de um worker que
// caiu. Abaixo de maxTranscodeAttempts, o job volta para a fila; no limite,
// passa para 'failed', como em FailTranscodeJob, para que um job que sempre
// derruba o worker não se repita para sempre. reaped conta todos os jobs
// tratados; deadLettered, só os que falharam de vez.
func (s *Service) ReapExpiredTranscodeLeases(ctx context.Context) (reaped, deadLettered int, err error) {
	reaped, deadLettered, err = s.repo.ReapExpiredTranscodeLeases(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("reap expired transcode leases: %w", err)
	}
	return reaped, deadLettered, nil
}

// deletionListLimit limita quantas exclusões ProcessDeletionQueue pega por
// vez. A fila tem pouco volume, então o valor não precisa ser configurável.
const deletionListLimit = 50

// deletionLeaseDuration só precisa durar mais que uma execução de
// ProcessDeletionQueue. O lote inteiro termina nela, então não há heartbeat
// para renovar o lease.
const deletionLeaseDuration = 5 * time.Minute

// EnqueueDeletion agenda a remoção de todos os arquivos publicados de
// clipID. O pedido fica no banco, então uma falha passageira não deixa
// arquivos para trás.
//
// Se a mídia ainda não estiver pronta, agenda também a remoção do original,
// que nada mais apagaria: só uma transcodificação concluída o remove. Numa
// mídia pronta, o worker já apagou o original, embora source_key continue
// preenchida, então não há o que agendar.
func (s *Service) EnqueueDeletion(ctx context.Context, clipID uuid.UUID) error {
	prefix := fmt.Sprintf("clips/%s/", clipID)
	if _, err := s.repo.EnqueueDeletion(ctx, clipID, s.config.MediaBucket, prefix); err != nil {
		return fmt.Errorf("enqueue deletion for clip %s: %w", clipID, err)
	}

	asset, err := s.repo.Get(ctx, clipID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return fmt.Errorf("get media asset for clip %s: %w", clipID, err)
	}
	if asset.Status == StatusReady || asset.SourceKey == nil {
		return nil
	}
	ingestPrefix := IngestPrefixFromSourceKey(*asset.SourceKey)
	if ingestPrefix == "" {
		return nil
	}
	if _, err := s.repo.EnqueueDeletion(ctx, clipID, s.config.IngestBucket, ingestPrefix); err != nil {
		return fmt.Errorf("enqueue ingest deletion for clip %s: %w", clipID, err)
	}
	return nil
}

// IngestPrefixFromSourceKey converte ingest/{id}/source.ext em ingest/{id}/.
// EnqueueDeletion e o worker usam esse prefixo para apagar o original. O id
// do prefixo não é o do clipe, então só dá para obtê-lo a partir de
// source_key. Para uma chave vazia ou fora desse formato, devolve "", e quem
// chama não pode apagar nada: com um prefixo vazio, DeletePrefix apagaria o
// bucket de entrada inteiro.
func IngestPrefixFromSourceKey(sourceKey string) string {
	dir := path.Dir(sourceKey)
	if dir == "." || dir == "/" || dir == "ingest" {
		return ""
	}
	if !strings.HasPrefix(dir, "ingest/") {
		return ""
	}
	if !strings.HasSuffix(dir, "/") {
		dir += "/"
	}
	return dir
}

// ProcessDeletionQueue tenta uma vez cada exclusão pendente. Primeiro
// reivindica o lote (FOR UPDATE SKIP LOCKED, em nome de workerID), para que
// dois workers não processem a mesma linha. Uma falha volta para a fila com
// um intervalo maior e não interrompe as outras. Devolve quantas deram certo
// e quantas continuam pendentes.
func (s *Service) ProcessDeletionQueue(ctx context.Context, workerID string) (succeeded, failed int, err error) {
	due, err := s.repo.ClaimDueDeletions(ctx, workerID, deletionLeaseDuration, deletionListLimit)
	if err != nil {
		return 0, 0, fmt.Errorf("claim due deletions: %w", err)
	}

	for _, d := range due {
		if err := s.blobs.DeletePrefix(ctx, d.Bucket, d.Prefix); err != nil {
			slog.ErrorContext(ctx, "apagar arquivos da mídia", "error", err, "deletion_id", d.ID, "prefix", d.Prefix)
			if failErr := s.repo.FailDeletion(ctx, d.ID, err.Error()); failErr != nil {
				slog.ErrorContext(ctx, "registrar falha da exclusão", "error", failErr, "deletion_id", d.ID)
			}
			failed++
			continue
		}
		if err := s.repo.CompleteDeletion(ctx, d.ID); err != nil {
			slog.ErrorContext(ctx, "concluir exclusão", "error", err, "deletion_id", d.ID)
			failed++
			continue
		}
		succeeded++
	}
	return succeeded, failed, nil
}

// ReapExpiredMediaDeletionLeases conta um lease vencido em cada exclusão
// cujo lease venceu antes do fim, recuperando as de um worker que caiu no
// meio do lote. Abaixo de maxDeletionReapAttempts, ela volta para a fila; no
// limite, passa para 'failed', o único estado final de falha desta fila.
func (s *Service) ReapExpiredMediaDeletionLeases(ctx context.Context) (reaped, deadLettered int, err error) {
	reaped, deadLettered, err = s.repo.ReapExpiredMediaDeletionLeases(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("reap expired media deletion leases: %w", err)
	}
	return reaped, deadLettered, nil
}

// MediaDeletionQueueDepth alimenta worker_media_deletion_queue_depth com as
// exclusões na fila ou em execução.
func (s *Service) MediaDeletionQueueDepth(ctx context.Context) (int64, error) {
	n, err := s.repo.CountPendingMediaDeletions(ctx)
	if err != nil {
		return 0, fmt.Errorf("media deletion queue depth: %w", err)
	}
	return n, nil
}

// GlobalStorageUsage alimenta worker_storage_bytes_used com o total de bytes
// publicados.
func (s *Service) GlobalStorageUsage(ctx context.Context) (int64, error) {
	used, err := s.repo.SumReadyBytes(ctx)
	if err != nil {
		return 0, fmt.Errorf("sum ready bytes: %w", err)
	}
	return used, nil
}

// TranscodeQueueDepth alimenta worker_transcode_queue_depth.
func (s *Service) TranscodeQueueDepth(ctx context.Context) (int64, error) {
	n, err := s.repo.CountQueuedTranscodeJobs(ctx)
	if err != nil {
		return 0, fmt.Errorf("count queued transcode jobs: %w", err)
	}
	return n, nil
}
