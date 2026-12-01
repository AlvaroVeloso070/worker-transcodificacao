package testutil

import (
	"context"
	"database/sql"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// As exclusões gravadas antes da migration 00002 precisam continuar na fila,
// sem mudar de estado, com a contagem de leases vencidos em zero. Desfazer a
// migration também não pode apagá-las.
func TestMigration00002_KeepsExistingDeletions(t *testing.T) {
	connString := startPostgres(t)
	ctx := context.Background()

	withGoose(t, connString, func(db *sql.DB) {
		require.NoError(t, goose.UpTo(db, ".", 1))
		_, err := db.ExecContext(ctx, `
			INSERT INTO media_deletions (bucket, prefix, attempts, status) VALUES
				('media', 'clips/a/', 2, 'queued'),
				('media', 'clips/b/', 2, 'running'),
				('media', 'clips/c/', 3, 'failed')`)
		require.NoError(t, err)

		require.NoError(t, goose.UpTo(db, ".", 2))
		require.Equal(t, 3, countRows(t, db, `
			SELECT COUNT(*) FROM media_deletions
			WHERE expired_leases = 0 AND (prefix, attempts, status) IN (
				('clips/a/', 2, 'queued'), ('clips/b/', 2, 'running'), ('clips/c/', 3, 'failed'))`))

		require.NoError(t, goose.DownTo(db, ".", 1))
		require.Equal(t, 3, countRows(t, db, `SELECT COUNT(*) FROM media_deletions`))
		require.Equal(t, 0, countRows(t, db, `
			SELECT COUNT(*) FROM information_schema.columns
			WHERE table_name = 'media_deletions' AND column_name = 'expired_leases'`))
	})
}

func countRows(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRowContext(context.Background(), query).Scan(&n))
	return n
}
