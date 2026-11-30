package testutil

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// ClipBuilder monta uma linha de clips. Cada teste declara só o que importa
// para ele.
type ClipBuilder struct {
	status string
}

// NewClip começa com um clipe publicado.
func NewClip() *ClipBuilder {
	return &ClipBuilder{status: "published"}
}

// WithStatus troca o status padrão, 'published'.
func (b *ClipBuilder) WithStatus(status string) *ClipBuilder {
	b.status = status
	return b
}

// Build insere o clipe e devolve o id.
func (b *ClipBuilder) Build(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()

	var clipID uuid.UUID
	err := pool.QueryRow(context.Background(), `
		INSERT INTO clips (status, published_at)
		VALUES ($1::clip_status, CASE WHEN $1::clip_status = 'published' THEN now() END)
		RETURNING id`,
		b.status,
	).Scan(&clipID)
	require.NoError(t, err, "insert fixture clip")
	return clipID
}

// MediaBuilder monta uma linha de media_assets.
type MediaBuilder struct {
	clipID          uuid.UUID
	status          string
	totalBytes      int64
	durationSeconds *int32
	sourceKey       *string
}

// NewMedia começa com uma mídia 'ready' para clipID.
func NewMedia(clipID uuid.UUID) *MediaBuilder {
	return &MediaBuilder{clipID: clipID, status: "ready"}
}

// WithStatus troca o status padrão, 'ready'.
func (b *MediaBuilder) WithStatus(status string) *MediaBuilder {
	b.status = status
	return b
}

// WithTotalBytes define o total de bytes publicados.
func (b *MediaBuilder) WithTotalBytes(n int64) *MediaBuilder {
	b.totalBytes = n
	return b
}

// WithDurationSeconds define a duração declarada.
func (b *MediaBuilder) WithDurationSeconds(n int32) *MediaBuilder {
	b.durationSeconds = &n
	return b
}

// WithSourceKey define a chave do original, que vai para
// media.TranscodeJob.SourceKey quando o job é reivindicado.
func (b *MediaBuilder) WithSourceKey(key string) *MediaBuilder {
	b.sourceKey = &key
	return b
}

// Insert grava a linha de media_assets.
func (b *MediaBuilder) Insert(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()

	_, err := pool.Exec(context.Background(), `
		INSERT INTO media_assets (clip_id, status, storage_prefix, source_key, total_bytes, duration_seconds)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		b.clipID, b.status, "clips/"+b.clipID.String()+"/", b.sourceKey, b.totalBytes, b.durationSeconds,
	)
	require.NoError(t, err, "insert fixture media asset")
}
