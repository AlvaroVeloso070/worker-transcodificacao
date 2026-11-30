// Package testutil reúne o que os testes de integração compartilham: os
// containers do Postgres e do storage e a criação de dados de teste.
package testutil

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/AlvaroVeloso070/worker-transcodificacao/db/migrations"
)

// gooseMu protege toda a sequência SetBaseFS, SetDialect e Up. O goose
// guarda o dialeto numa variável global que o próprio Up lê, então dois
// testes simultâneos entrariam em conflito. Cada migração leva poucos
// milissegundos, e o restante dos testes continua em paralelo.
var gooseMu sync.Mutex

// NewDB inicia um container do Postgres com as migrations aplicadas e
// devolve um pool de conexões. O container é removido no fim do teste.
func NewDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	connString := startPostgres(t)
	applyMigrations(t, connString)
	return openPool(t, connString)
}

func startPostgres(t *testing.T) string {
	t.Helper()

	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	ctx := context.Background()
	container, err := tcpostgres.Run(ctx, "postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73",
		tcpostgres.WithDatabase("worker_test"),
		tcpostgres.WithUsername("worker"),
		tcpostgres.WithPassword("worker"),
		tcpostgres.BasicWaitStrategies(),
	)
	require.NoError(t, err, "start postgres container")
	t.Cleanup(func() {
		require.NoError(t, container.Terminate(context.Background()))
	})

	connString, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	return connString
}

func openPool(t *testing.T, connString string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), connString)
	require.NoError(t, err, "open connection pool")
	t.Cleanup(pool.Close)
	return pool
}

func applyMigrations(t *testing.T, connString string) {
	t.Helper()
	withGoose(t, connString, func(db *sql.DB) {
		require.NoError(t, goose.Up(db, "."))
	})
}

func withGoose(t *testing.T, connString string, fn func(*sql.DB)) {
	t.Helper()

	db, err := sql.Open("pgx", connString)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	gooseMu.Lock()
	defer gooseMu.Unlock()

	goose.SetBaseFS(migrations.FS)
	require.NoError(t, goose.SetDialect("postgres"))
	fn(db)
}
