package testutil_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

func TestNewDB_AppliesMigrationsAndAcceptsQueries(t *testing.T) {
	pool := testutil.NewDB(t)

	var tables int
	err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = 'public'
		  AND table_name IN ('clips', 'media_assets', 'media_renditions', 'transcode_jobs', 'media_deletions')`,
	).Scan(&tables)

	require.NoError(t, err)
	require.Equal(t, 5, tables, "a migration 00001 precisa criar as cinco tabelas")
}
