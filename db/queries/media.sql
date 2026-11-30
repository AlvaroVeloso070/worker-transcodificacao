-- name: GetMediaAsset :one
-- O progresso vem do job ativo do clipe, se houver: o índice único parcial
-- garante no máximo um. queue_position começa em 1 e fica nula quando o job
-- não está na fila; a contagem percorre só os jobs que estão à frente.
SELECT ma.*, tj.progress AS transcode_progress,
    CASE WHEN tj.status = 'queued' THEN (
        SELECT (COUNT(*) + 1)::int FROM transcode_jobs tj2
        WHERE tj2.status = 'queued' AND (tj2.created_at, tj2.id) < (tj.created_at, tj.id)
    ) END AS queue_position,
    COALESCE(renditions.renditions_json, '[]'::jsonb) AS renditions_json
FROM media_assets ma
LEFT JOIN transcode_jobs tj ON tj.clip_id = ma.clip_id AND tj.status IN ('queued', 'running')
LEFT JOIN LATERAL (
    SELECT jsonb_agg(jsonb_build_object(
        'name', mr.name, 'width', mr.width, 'height', mr.height, 'fps', mr.fps,
        'bandwidthBps', mr.bandwidth_bps, 'playlistKey', mr.playlist_key
    ) ORDER BY mr.bandwidth_bps) AS renditions_json
    FROM media_renditions mr
    WHERE mr.clip_id = ma.clip_id
) renditions ON true
WHERE ma.clip_id = $1;

-- name: SumReadyMediaBytes :one
-- Total publicado. Um clipe apagado deixa de contar na hora, mesmo antes de
-- a fila de exclusão remover os arquivos.
SELECT COALESCE(SUM(ma.total_bytes), 0)::bigint
FROM media_assets ma
JOIN clips c ON c.id = ma.clip_id
WHERE ma.status = 'ready' AND c.deleted_at IS NULL;

-- name: InsertMediaDeletion :one
-- Fica gravada no banco, então a remoção sobrevive a uma queda do worker.
INSERT INTO media_deletions (clip_id, bucket, prefix)
VALUES ($1, $2, $3)
RETURNING *;

-- name: DeleteMediaDeletion :exec
-- Apagar a linha é o registro de sucesso.
DELETE FROM media_deletions WHERE id = $1;

-- name: LockMediaDeletionForFail :one
-- Lê attempts com a linha travada, antes de calcular a próxima tentativa.
SELECT attempts FROM media_deletions WHERE id = $1 FOR UPDATE;

-- name: RequeueMediaDeletion :exec
-- Também desfaz a reivindicação; sem isso, a linha ficaria presa em 'running'.
UPDATE media_deletions
SET attempts = $2, run_after = $3, last_error = $4,
    status = 'queued', locked_by = NULL, lease_expires_at = NULL
WHERE id = $1;

-- name: CountPendingMediaDeletions :one
SELECT COUNT(*)
FROM media_deletions
WHERE status IN ('queued', 'running');

-- name: CountQueuedTranscodeJobs :one
-- Jobs à espera de um worker, sem contar clipes apagados.
SELECT COUNT(*)
FROM transcode_jobs tj
JOIN clips c ON c.id = tj.clip_id AND c.deleted_at IS NULL
WHERE tj.status = 'queued';
