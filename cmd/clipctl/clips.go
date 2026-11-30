package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
)

var (
	errUnsupportedExtension = errors.New("extensão não aceita: use mp4, mov ou mkv")
	errInvalidDuration      = errors.New("a duração não pode ser negativa")
	errNotDeletable         = errors.New("clipe não encontrado ou ainda em processamento")
)

var allowedExtensions = map[string]bool{"mp4": true, "mov": true, "mkv": true}

type enqueueResult struct {
	ClipID    uuid.UUID `json:"clipId"`
	JobID     uuid.UUID `json:"jobId"`
	SourceKey string    `json:"sourceKey"`
}

// enqueue envia o vídeo e só depois grava o clipe e o job, numa transação
// só. Na ordem inversa, o worker poderia pegar o job antes de o arquivo
// existir. Os prefixos são sempre gerados aqui, nunca recebidos de fora: um
// prefixo vazio faria DeletePrefix apagar o bucket inteiro.
func enqueue(ctx context.Context, pool *pgxpool.Pool, blobs media.BlobStore, ingestBucket, path string, duration int) (enqueueResult, error) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	if !allowedExtensions[ext] {
		return enqueueResult{}, errUnsupportedExtension
	}
	if duration < 0 {
		return enqueueResult{}, errInvalidDuration
	}

	f, err := os.Open(path) //nolint:gosec // G703: abrir o arquivo indicado por quem usa a ferramenta é o objetivo dela
	if err != nil {
		return enqueueResult{}, fmt.Errorf("abrir vídeo: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return enqueueResult{}, fmt.Errorf("ler tamanho do vídeo: %w", err)
	}

	ingestPrefix := "ingest/" + uuid.NewString() + "/"
	result := enqueueResult{ClipID: uuid.New(), SourceKey: ingestPrefix + "source." + ext}
	if err := blobs.Put(ctx, ingestBucket, result.SourceKey, f, media.PutOptions{}); err != nil {
		return enqueueResult{}, fmt.Errorf("enviar vídeo: %w", err)
	}

	// Duração nula significa "não declarada": o worker não faz a comparação.
	var declared *int
	if duration > 0 {
		declared = &duration
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO clips (id, status) VALUES ($1, 'uploading')`,
			result.ClipID,
		); err != nil {
			return fmt.Errorf("criar clipe: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO media_assets (clip_id, status, storage_prefix, source_key, source_bytes, duration_seconds)
			VALUES ($1, 'queued', $2, $3, $4, $5)`,
			result.ClipID, "clips/"+result.ClipID.String()+"/", result.SourceKey, info.Size(), declared,
		); err != nil {
			return fmt.Errorf("criar mídia: %w", err)
		}
		// O gatilho da tabela avisa os workers assim que a transação termina.
		if err := tx.QueryRow(ctx, `
			INSERT INTO transcode_jobs (clip_id) VALUES ($1) RETURNING id`,
			result.ClipID,
		).Scan(&result.JobID); err != nil {
			return fmt.Errorf("criar job: %w", err)
		}
		return nil
	})
	if err != nil {
		if cleanupErr := blobs.DeletePrefix(ctx, ingestBucket, ingestPrefix); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("apagar vídeo enviado: %w", cleanupErr))
		}
		return enqueueResult{}, err
	}
	return result, nil
}

// deleteClip marca o clipe como apagado e agenda a remoção dos arquivos. Um
// clipe em processamento é recusado, porque o worker ainda escreveria nele.
// As duas etapas não são atômicas; se a segunda falhar, basta repetir o
// comando, e uma exclusão repetida na fila não causa problema.
func deleteClip(ctx context.Context, pool *pgxpool.Pool, svc *media.Service, clipID uuid.UUID) error {
	tag, err := pool.Exec(ctx, `
		UPDATE clips SET deleted_at = COALESCE(deleted_at, now()), updated_at = now()
		WHERE id = $1 AND status IN ('published', 'failed')`,
		clipID,
	)
	if err != nil {
		return fmt.Errorf("marcar clipe como apagado: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errNotDeletable
	}
	return svc.EnqueueDeletion(ctx, clipID)
}
