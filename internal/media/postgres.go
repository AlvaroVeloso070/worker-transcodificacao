package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	db "github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/db/gen"
)

// PostgresRepository implementa Repository com as consultas geradas pelo
// sqlc. pool é usado nas transações e no SQL que o sqlc não cobre.
type PostgresRepository struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewPostgresRepository cria um PostgresRepository que usa pool.
func NewPostgresRepository(pool *pgxpool.Pool) *PostgresRepository {
	return &PostgresRepository{pool: pool, q: db.New(pool)}
}

var _ Repository = (*PostgresRepository)(nil)

// Get implementa Repository. A mesma consulta traz as qualidades
// (renditions_json), para não precisar de uma segunda ida ao banco.
func (r *PostgresRepository) Get(ctx context.Context, clipID uuid.UUID) (Asset, error) {
	row, err := r.q.GetMediaAsset(ctx, toPgUUID(clipID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Asset{}, ErrNotFound
	}
	if err != nil {
		return Asset{}, fmt.Errorf("get media asset %s: %w", clipID, err)
	}

	renditions, err := parseRenditionsJSON(row.RenditionsJson)
	if err != nil {
		return Asset{}, fmt.Errorf("parse renditions for %s: %w", clipID, err)
	}

	return toDomain(row, renditions), nil
}

// SumReadyBytes implementa Repository.
func (r *PostgresRepository) SumReadyBytes(ctx context.Context) (int64, error) {
	n, err := r.q.SumReadyMediaBytes(ctx)
	if err != nil {
		return 0, fmt.Errorf("sum ready media bytes: %w", err)
	}
	return n, nil
}

// ClaimTranscodeJob implementa Repository.
func (r *PostgresRepository) ClaimTranscodeJob(ctx context.Context, workerID string, leaseDuration time.Duration) (TranscodeJob, error) {
	var job TranscodeJob
	var trimStart, trimEnd pgtype.Int4
	var attempts int16
	var clipID uuid.UUID
	leaseExpiresAt := time.Now().Add(leaseDuration)

	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			UPDATE transcode_jobs
			SET status = 'running', locked_by = $1, lease_expires_at = $2, updated_at = now()
			WHERE id = (
				SELECT tj.id FROM transcode_jobs tj
				 JOIN clips c ON c.id = tj.clip_id AND c.deleted_at IS NULL
				 WHERE tj.status = 'queued' AND tj.run_after <= now()
				 ORDER BY tj.created_at, tj.id
				   FOR UPDATE SKIP LOCKED
				 LIMIT 1
			)
			RETURNING id, clip_id, trim_start_ms, trim_end_ms, attempts`,
			workerID, leaseExpiresAt,
		)
		if err := row.Scan(&job.ID, &clipID, &trimStart, &trimEnd, &attempts); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoTranscodeJobAvailable
			}
			return fmt.Errorf("claim transcode job: %w", err)
		}

		var sourceKey pgtype.Text
		var storagePrefix string
		var declaredDuration pgtype.Int4
		if err := tx.QueryRow(ctx, `
			SELECT source_key, storage_prefix, duration_seconds FROM media_assets WHERE clip_id = $1`,
			clipID,
		).Scan(&sourceKey, &storagePrefix, &declaredDuration); err != nil {
			return fmt.Errorf("look up media asset for claimed job: %w", err)
		}

		job.ClipID = clipID
		job.Status = TranscodeJobRunning
		job.Attempts = attempts
		job.SourceKey = sourceKey.String
		job.StoragePrefix = storagePrefix
		if declaredDuration.Valid {
			job.DeclaredDurationSeconds = declaredDuration.Int32
		}
		if trimStart.Valid {
			v := trimStart.Int32
			job.TrimStartMs = &v
		}
		if trimEnd.Valid {
			v := trimEnd.Int32
			job.TrimEndMs = &v
		}
		if _, err := tx.Exec(ctx, `
			UPDATE media_assets SET status = 'transcoding', updated_at = now() WHERE clip_id = $1`,
			clipID,
		); err != nil {
			return fmt.Errorf("mark media asset transcoding: %w", err)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrNoTranscodeJobAvailable) {
			return TranscodeJob{}, ErrNoTranscodeJobAvailable
		}
		return TranscodeJob{}, fmt.Errorf("claim transcode job: %w", err)
	}
	return job, nil
}

// HeartbeatTranscodeJob implementa Repository.
func (r *PostgresRepository) HeartbeatTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID string, leaseDuration time.Duration) error {
	leaseExpiresAt := time.Now().Add(leaseDuration)
	tag, err := r.pool.Exec(ctx, `
		UPDATE transcode_jobs
		SET lease_expires_at = $1, updated_at = now()
		WHERE id = $2 AND locked_by = $3 AND status = 'running'`,
		leaseExpiresAt, jobID, workerID,
	)
	if err != nil {
		return fmt.Errorf("heartbeat transcode job %s: %w", jobID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTranscodeJobNotFound
	}
	return nil
}

// RecordTranscodeProgress implementa Repository. Confere locked_by e status
// para que um worker que perdeu o lease não sobrescreva o progresso do novo
// dono.
func (r *PostgresRepository) RecordTranscodeProgress(ctx context.Context, jobID uuid.UUID, workerID string, progress int32) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE transcode_jobs SET progress = $1, updated_at = now()
		WHERE id = $2 AND locked_by = $3 AND status = 'running'`,
		progress, jobID, workerID,
	)
	if err != nil {
		return fmt.Errorf("record transcode progress %s: %w", jobID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTranscodeJobNotFound
	}
	return nil
}

// CompleteTranscodeJob implementa Repository. Confere locked_by e status
// pelo mesmo motivo de RecordTranscodeProgress: um worker que perdeu o lease
// poderia publicar por cima do resultado do novo dono.
func (r *PostgresRepository) CompleteTranscodeJob(ctx context.Context, jobID, clipID uuid.UUID, workerID string, result TranscodeResult) error {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE transcode_jobs SET status = 'succeeded', progress = 100, updated_at = now()
			WHERE id = $1 AND locked_by = $2 AND status = 'running'`,
			jobID, workerID,
		)
		if err != nil {
			return fmt.Errorf("mark transcode job succeeded: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrTranscodeJobNotFound
		}

		if _, err := tx.Exec(ctx, `
			UPDATE media_assets
			SET status = 'ready',
			    mezzanine_key = $1, mezzanine_bytes = $2, mezzanine_from_source = $3,
			    hls_master_key = $4, poster_key = $5,
			    total_bytes = $6, width = $7, height = $8, fps = $9, duration_seconds = $10,
			    video_codec = $11, audio_track_count = $12,
			    ready_at = now(), updated_at = now()
			WHERE clip_id = $13`,
			result.MezzanineKey, result.MezzanineBytes, result.MezzanineFromSource,
			result.HLSMasterKey, result.PosterKey,
			result.TotalBytes, result.Width, result.Height, result.FPS, result.DurationSeconds,
			string(result.VideoCodec), result.AudioTrackCount,
			clipID,
		); err != nil {
			return fmt.Errorf("mark media asset ready: %w", err)
		}

		for _, rendition := range result.Renditions {
			if _, err := tx.Exec(ctx, `
				INSERT INTO media_renditions (clip_id, name, width, height, fps, bandwidth_bps, playlist_key, bytes)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (clip_id, name) DO UPDATE SET
					width = EXCLUDED.width, height = EXCLUDED.height, fps = EXCLUDED.fps,
					bandwidth_bps = EXCLUDED.bandwidth_bps, playlist_key = EXCLUDED.playlist_key, bytes = EXCLUDED.bytes`,
				clipID, rendition.Name, rendition.Width, rendition.Height, rendition.FPS,
				rendition.BandwidthBPS, rendition.PlaylistKey, rendition.Bytes,
			); err != nil {
				return fmt.Errorf("insert media rendition %q: %w", rendition.Name, err)
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE clips SET status = 'published', published_at = now() WHERE id = $1`,
			clipID,
		); err != nil {
			return fmt.Errorf("mark clip published: %w", err)
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("complete transcode job %s: %w", jobID, err)
	}
	return nil
}

// reapedTranscodeMessage é o erro que ReapExpiredTranscodeLeases grava. O
// reaper só sabe que o heartbeat parou, não o motivo.
const reapedTranscodeMessage = "Worker perdeu o job (lease expirada)."

// applyTranscodeFailureLocked registra uma tentativa que falhou num job já
// travado (FOR UPDATE, na transação tx). FailTranscodeJob e
// ReapExpiredTranscodeLeases usam a mesma regra, então um job chega a
// 'failed' por qualquer um dos caminhos, em vez de se repetir para sempre.
// attempts é o valor antes do incremento.
func applyTranscodeFailureLocked(ctx context.Context, tx pgx.Tx, jobID, clipID uuid.UUID, attempts int16, message string) (terminal bool, err error) {
	attempts++
	if attempts < maxTranscodeAttempts {
		runAfter := nextRunAfter(attempts)
		if _, err := tx.Exec(ctx, `
			UPDATE transcode_jobs
			SET status = 'queued', attempts = $1, run_after = $2,
			    locked_by = NULL, lease_expires_at = NULL, last_error = $3, updated_at = now()
			WHERE id = $4`,
			attempts, runAfter, message, jobID,
		); err != nil {
			return false, fmt.Errorf("requeue transcode job: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE media_assets SET status = 'queued', updated_at = now() WHERE clip_id = $1`,
			clipID,
		); err != nil {
			return false, fmt.Errorf("mark media asset queued: %w", err)
		}
		return false, nil
	}

	if _, err := tx.Exec(ctx, `
		UPDATE transcode_jobs
		SET status = 'failed', attempts = $1, locked_by = NULL, lease_expires_at = NULL,
		    last_error = $2, updated_at = now()
		WHERE id = $3`,
		attempts, message, jobID,
	); err != nil {
		return false, fmt.Errorf("mark transcode job failed: %w", err)
	}
	// O original fica no storage de propósito, mesmo numa falha definitiva.
	if _, err := tx.Exec(ctx, `
		UPDATE media_assets SET status = 'failed', error_message = $1, updated_at = now() WHERE clip_id = $2`,
		message, clipID,
	); err != nil {
		return false, fmt.Errorf("mark media asset failed: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE clips SET status = 'failed', updated_at = now() WHERE id = $1`,
		clipID,
	); err != nil {
		return false, fmt.Errorf("mark clip failed: %w", err)
	}
	return true, nil
}

// FailTranscodeJob implementa Repository. Confere locked_by e status ao
// travar a linha: um worker que perdeu o lease não pode contar a própria
// falha no job do novo dono, e um job concluído não pode voltar para a fila.
// terminal só é true quando o job passa para 'failed', na terceira tentativa.
func (r *PostgresRepository) FailTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID, message string) (bool, error) {
	var terminal bool
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var clipID uuid.UUID
		var attempts int16
		if err := tx.QueryRow(ctx, `
			SELECT clip_id, attempts FROM transcode_jobs
			WHERE id = $1 AND locked_by = $2 AND status = 'running'
			FOR UPDATE`,
			jobID, workerID,
		).Scan(&clipID, &attempts); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTranscodeJobNotFound
			}
			return fmt.Errorf("lock transcode job: %w", err)
		}

		var err error
		terminal, err = applyTranscodeFailureLocked(ctx, tx, jobID, clipID, attempts, message)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrTranscodeJobNotFound) {
			return false, err
		}
		return false, fmt.Errorf("fail transcode job %s: %w", jobID, err)
	}
	return terminal, nil
}

// ReleaseTranscodeJob implementa Repository. Confere locked_by para que um
// worker que já perdeu o job não devolva à fila o job de outro.
func (r *PostgresRepository) ReleaseTranscodeJob(ctx context.Context, jobID uuid.UUID, workerID string) error {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var clipID uuid.UUID
		if err := tx.QueryRow(ctx, `
			UPDATE transcode_jobs
			SET status = 'queued', run_after = now(), locked_by = NULL, lease_expires_at = NULL, updated_at = now()
			WHERE id = $1 AND locked_by = $2 AND status = 'running'
			RETURNING clip_id`,
			jobID, workerID,
		).Scan(&clipID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTranscodeJobNotFound
			}
			return fmt.Errorf("release transcode job: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE media_assets SET status = 'queued', updated_at = now() WHERE clip_id = $1`,
			clipID,
		); err != nil {
			return fmt.Errorf("mark media asset queued: %w", err)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrTranscodeJobNotFound) {
			return err
		}
		return fmt.Errorf("release transcode job %s: %w", jobID, err)
	}
	return nil
}

// ReapExpiredTranscodeLeases implementa Repository. Aplica
// applyTranscodeFailureLocked a cada job em execução com lease vencido, para
// que um job que sempre derruba o worker acabe em 'failed'. O SKIP LOCKED
// impede que duas execuções simultâneas tratem o mesmo job duas vezes.
func (r *PostgresRepository) ReapExpiredTranscodeLeases(ctx context.Context) (reaped, deadLettered int, err error) {
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, clip_id, attempts FROM transcode_jobs
			WHERE status = 'running' AND lease_expires_at < now()
			FOR UPDATE SKIP LOCKED`,
		)
		if err != nil {
			return fmt.Errorf("select expired transcode leases: %w", err)
		}
		type expiredJob struct {
			id, clipID uuid.UUID
			attempts   int16
		}
		var expired []expiredJob
		for rows.Next() {
			var e expiredJob
			if err := rows.Scan(&e.id, &e.clipID, &e.attempts); err != nil {
				rows.Close()
				return fmt.Errorf("scan expired transcode lease: %w", err)
			}
			expired = append(expired, e)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate expired transcode leases: %w", err)
		}
		rows.Close()

		for _, e := range expired {
			terminal, err := applyTranscodeFailureLocked(ctx, tx, e.id, e.clipID, e.attempts, reapedTranscodeMessage)
			if err != nil {
				return fmt.Errorf("reap transcode job %s: %w", e.id, err)
			}
			reaped++
			if terminal {
				deadLettered++
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("reap expired transcode leases: %w", err)
	}
	return reaped, deadLettered, nil
}

// CountQueuedTranscodeJobs implementa Repository.
func (r *PostgresRepository) CountQueuedTranscodeJobs(ctx context.Context) (int64, error) {
	n, err := r.q.CountQueuedTranscodeJobs(ctx)
	if err != nil {
		return 0, fmt.Errorf("count queued transcode jobs: %w", err)
	}
	return n, nil
}

// EnqueueDeletion implementa Repository.
func (r *PostgresRepository) EnqueueDeletion(ctx context.Context, clipID uuid.UUID, bucket, prefix string) (Deletion, error) {
	row, err := r.q.InsertMediaDeletion(ctx, db.InsertMediaDeletionParams{
		ClipID: toPgUUID(clipID),
		Bucket: bucket,
		Prefix: prefix,
	})
	if err != nil {
		return Deletion{}, fmt.Errorf("enqueue deletion for clip %s: %w", clipID, err)
	}
	return toDeletionDomain(row), nil
}

// ClaimDueDeletions implementa Repository. Como em ClaimTranscodeJob, o SKIP
// LOCKED impede que dois workers peguem a mesma linha. O lote termina em uma
// execução de ProcessDeletionQueue, então leaseDuration só precisa durar
// mais que ela, sem heartbeat.
func (r *PostgresRepository) ClaimDueDeletions(ctx context.Context, workerID string, leaseDuration time.Duration, limit int32) ([]Deletion, error) {
	leaseExpiresAt := time.Now().Add(leaseDuration)
	rows, err := r.pool.Query(ctx, `
		UPDATE media_deletions
		SET status = 'running', locked_by = $1, lease_expires_at = $2
		WHERE id IN (
			SELECT id FROM media_deletions
			 WHERE status = 'queued' AND run_after <= now()
			 ORDER BY run_after
			   FOR UPDATE SKIP LOCKED
			 LIMIT $3
		)
		RETURNING id, clip_id, bucket, prefix, attempts, run_after, last_error`,
		workerID, leaseExpiresAt, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("claim due deletions: %w", err)
	}
	defer rows.Close()

	var deletions []Deletion
	for rows.Next() {
		var d Deletion
		var id, clipID pgtype.UUID
		var runAfter pgtype.Timestamptz
		var lastError pgtype.Text
		if err := rows.Scan(&id, &clipID, &d.Bucket, &d.Prefix, &d.Attempts, &runAfter, &lastError); err != nil {
			return nil, fmt.Errorf("scan claimed deletion: %w", err)
		}
		d.ID = uuid.UUID(id.Bytes)
		if clipID.Valid {
			v := uuid.UUID(clipID.Bytes)
			d.ClipID = &v
		}
		d.RunAfter = runAfter.Time
		if lastError.Valid {
			v := lastError.String
			d.LastError = &v
		}
		deletions = append(deletions, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate claimed deletions: %w", err)
	}
	return deletions, nil
}

// CompleteDeletion implementa Repository.
func (r *PostgresRepository) CompleteDeletion(ctx context.Context, id uuid.UUID) error {
	if err := r.q.DeleteMediaDeletion(ctx, toPgUUID(id)); err != nil {
		return fmt.Errorf("complete deletion %s: %w", id, err)
	}
	return nil
}

// FailDeletion implementa Repository. Trava a linha antes de atualizá-la,
// como FailTranscodeJob, mas sempre a devolve à fila: aqui não há limite de
// tentativas.
func (r *PostgresRepository) FailDeletion(ctx context.Context, id uuid.UUID, message string) error {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		attempts, err := q.LockMediaDeletionForFail(ctx, toPgUUID(id))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrDeletionNotFound
			}
			return fmt.Errorf("lock media deletion: %w", err)
		}

		attempts++
		if err := q.RequeueMediaDeletion(ctx, db.RequeueMediaDeletionParams{
			ID:        toPgUUID(id),
			Attempts:  attempts,
			RunAfter:  pgtype.Timestamptz{Time: nextDeletionRunAfter(attempts), Valid: true},
			LastError: pgtype.Text{String: message, Valid: true},
		}); err != nil {
			return fmt.Errorf("requeue media deletion: %w", err)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrDeletionNotFound) {
			return err
		}
		return fmt.Errorf("fail deletion %s: %w", id, err)
	}
	return nil
}

// reapedDeletionMessage é o erro que ReapExpiredMediaDeletionLeases grava.
// Como em reapedTranscodeMessage, o reaper não sabe por que o worker parou.
const reapedDeletionMessage = "Worker perdeu a exclusão (lease expirada)."

// maxDeletionReapAttempts limita só as quedas repetidas detectadas pelo
// reaper, quando o *lease* de uma exclusão sempre vence porque o worker cai
// no meio do lote. Não limita as falhas comuns de DeletePrefix, que
// FailDeletion tenta de novo para sempre (deletion.go). O valor, três, é o
// mesmo de maxTranscodeAttempts.
const maxDeletionReapAttempts = 3

// ReapExpiredMediaDeletionLeases implementa Repository. Tem a mesma
// estrutura de ReapExpiredTranscodeLeases: trava as linhas com SKIP LOCKED,
// incrementa expired_leases e devolve cada uma à fila ou, em
// maxDeletionReapAttempts, a passa para 'failed'. Não altera attempts, que
// conta só as falhas comuns. É o único caminho para 'failed' nesta fila; as
// falhas comuns são repetidas para sempre, de propósito.
func (r *PostgresRepository) ReapExpiredMediaDeletionLeases(ctx context.Context) (reaped, deadLettered int, err error) {
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, expired_leases FROM media_deletions
			WHERE status = 'running' AND lease_expires_at < now()
			FOR UPDATE SKIP LOCKED`,
		)
		if err != nil {
			return fmt.Errorf("select expired media deletion leases: %w", err)
		}
		type expiredDeletion struct {
			id            uuid.UUID
			expiredLeases int16
		}
		var expired []expiredDeletion
		for rows.Next() {
			var e expiredDeletion
			if err := rows.Scan(&e.id, &e.expiredLeases); err != nil {
				rows.Close()
				return fmt.Errorf("scan expired media deletion lease: %w", err)
			}
			expired = append(expired, e)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate expired media deletion leases: %w", err)
		}
		rows.Close()

		for _, e := range expired {
			expiredLeases := e.expiredLeases + 1
			if expiredLeases < maxDeletionReapAttempts {
				// Espera 1 min e depois 2: falha comum não torna outra queda mais provável.
				if _, err := tx.Exec(ctx, `
					UPDATE media_deletions
					SET status = 'queued', expired_leases = $1, run_after = $2,
					    locked_by = NULL, lease_expires_at = NULL, last_error = $3
					WHERE id = $4`,
					expiredLeases, nextDeletionRunAfter(expiredLeases), reapedDeletionMessage, e.id,
				); err != nil {
					return fmt.Errorf("requeue reaped media deletion %s: %w", e.id, err)
				}
				reaped++
				continue
			}

			if _, err := tx.Exec(ctx, `
				UPDATE media_deletions
				SET status = 'failed', expired_leases = $1, locked_by = NULL, lease_expires_at = NULL, last_error = $2
				WHERE id = $3`,
				expiredLeases, reapedDeletionMessage, e.id,
			); err != nil {
				return fmt.Errorf("dead-letter reaped media deletion %s: %w", e.id, err)
			}
			reaped++
			deadLettered++
		}
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("reap expired media deletion leases: %w", err)
	}
	return reaped, deadLettered, nil
}

// CountPendingMediaDeletions implementa Repository.
func (r *PostgresRepository) CountPendingMediaDeletions(ctx context.Context) (int64, error) {
	n, err := r.q.CountPendingMediaDeletions(ctx)
	if err != nil {
		return 0, fmt.Errorf("count pending media deletions: %w", err)
	}
	return n, nil
}

func toDeletionDomain(row db.MediaDeletion) Deletion {
	d := Deletion{
		ID:       uuid.UUID(row.ID.Bytes),
		Bucket:   row.Bucket,
		Prefix:   row.Prefix,
		Attempts: row.Attempts,
		RunAfter: row.RunAfter.Time,
	}
	if row.ClipID.Valid {
		v := uuid.UUID(row.ClipID.Bytes)
		d.ClipID = &v
	}
	if row.LastError.Valid {
		v := row.LastError.String
		d.LastError = &v
	}
	return d
}

func toPgUUID(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

func toDomain(row db.GetMediaAssetRow, renditions []Rendition) Asset {
	a := Asset{
		ClipID:          uuid.UUID(row.ClipID.Bytes),
		Status:          Status(row.Status),
		VideoCodec:      VideoCodec(row.VideoCodec),
		AudioTrackCount: row.AudioTrackCount,
	}
	if row.DurationSeconds.Valid {
		v := row.DurationSeconds.Int32
		a.DurationSeconds = &v
	}
	if row.Width.Valid {
		v := row.Width.Int32
		a.Width = &v
	}
	if row.Height.Valid {
		v := row.Height.Int32
		a.Height = &v
	}
	if row.Fps.Valid {
		v := row.Fps.Int32
		a.FPS = &v
	}
	if row.ErrorMessage.Valid {
		v := row.ErrorMessage.String
		a.ErrorMessage = &v
	}
	if row.ReadyAt.Valid {
		v := row.ReadyAt.Time
		a.ReadyAt = &v
	}
	if row.TranscodeProgress.Valid {
		v := int32(row.TranscodeProgress.Int16)
		a.Progress = &v
	}
	if pos := int32PtrFromAny(row.QueuePosition); pos != nil {
		a.QueuePosition = pos
	}
	if row.HlsMasterKey.Valid {
		v := row.HlsMasterKey.String
		a.HLSMasterKey = &v
	}
	if row.MezzanineKey.Valid {
		v := row.MezzanineKey.String
		a.MezzanineKey = &v
	}
	if row.PosterKey.Valid {
		v := row.PosterKey.String
		a.PosterKey = &v
	}
	if row.SourceKey.Valid {
		v := row.SourceKey.String
		a.SourceKey = &v
	}

	a.Renditions = renditions
	return a
}

// renditionJSON é o formato de cada item que o jsonb_agg de GetMediaAsset
// gera em RenditionsJson.
type renditionJSON struct {
	Name         string `json:"name"`
	Width        int32  `json:"width"`
	Height       int32  `json:"height"`
	FPS          int32  `json:"fps"`
	BandwidthBPS int32  `json:"bandwidthBps"`
	PlaylistKey  string `json:"playlistKey"`
}

func parseRenditionsJSON(renditionsJSON []byte) ([]Rendition, error) {
	var rows []renditionJSON
	if err := json.Unmarshal(renditionsJSON, &rows); err != nil {
		return nil, fmt.Errorf("unmarshal renditions: %w", err)
	}
	renditions := make([]Rendition, len(rows))
	for i, rj := range rows {
		renditions[i] = Rendition{
			Name:         rj.Name,
			Width:        rj.Width,
			Height:       rj.Height,
			FPS:          rj.FPS,
			BandwidthBPS: rj.BandwidthBPS,
			PlaylistKey:  rj.PlaylistKey,
		}
	}
	return renditions, nil
}

func int32PtrFromAny(v any) *int32 {
	if v == nil {
		return nil
	}
	switch n := v.(type) {
	case int32:
		return &n
	case int64:
		i := int32(n)
		return &i
	case int:
		i := int32(n)
		return &i
	default:
		return nil
	}
}
