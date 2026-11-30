// Testes de listen: o que acorda os workers, a reconexão, as falhas antes do
// LISTEN e o cancelamento.
package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

// listenTimeout é menor que transcodePollInterval: o que listen faz na hora
// não pode passar a depender da espera entre as tentativas.
const listenTimeout = transcodePollInterval - 5*time.Second

// Um job novo e um job que volta para a fila acordam quem espera. São os
// gatilhos do banco que notificam, então o teste também confere se o canal é
// o mesmo nos dois lados.
func TestListen_WakesOnQueuedJobs(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)
	logs := captureLogs(t)
	l := startListen(t, pool)
	waitListening(t, pool, 0)
	clipID := testutil.NewClip().WithStatus("uploading").Build(t, pool)

	for _, sql := range []string{
		`INSERT INTO transcode_jobs (clip_id) VALUES ($1)`,
		`UPDATE transcode_jobs SET status = 'queued' WHERE clip_id = $1`,
	} {
		woken := l.wake.wait()
		requireNotWoken(t, woken)

		_, err := pool.Exec(context.Background(), sql, clipID)

		require.NoError(t, err)
		requireClosed(t, woken, "the notification never woke the waiters")
	}
	require.Empty(t, logs.recorded())
}

// Se a conexão cair, listen a devolve ao pool e começa a ouvir em outra na
// hora, sem registrar erro.
func TestListen_ReconnectsAfterLosingTheConnection(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)
	logs := captureLogs(t)
	l := startListen(t, pool)
	lost := waitListening(t, pool, 0)

	_, err := pool.Exec(context.Background(), `SELECT pg_terminate_backend($1)`, lost)
	require.NoError(t, err)
	waitListening(t, pool, lost)

	woken := l.wake.wait()
	_, err = pool.Exec(context.Background(), `SELECT pg_notify('transcode_jobs', '')`)
	require.NoError(t, err)
	requireClosed(t, woken, "the new connection never woke the waiters")
	waitAcquired(t, pool, 1)
	require.Empty(t, logs.recorded())
}

// Nenhum cancelamento pode deixar uma conexão presa, porque pool.Close
// espera todas serem devolvidas.
func TestListen_StopsWhenCanceled(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	t.Run("while waiting for a notification", func(t *testing.T) {
		logs := captureLogs(t)
		l := startListen(t, pool)
		waitListening(t, pool, 0)

		l.cancel()

		requireClosed(t, l.done, "listen never returned")
		waitAcquired(t, pool, 0)
		require.Empty(t, logs.recorded())
	})

	t.Run("while waiting for a connection", func(t *testing.T) {
		busy := newPool(t, pool, func(c *pgxpool.Config) { c.MaxConns = 1 })
		conn, err := busy.Acquire(context.Background())
		require.NoError(t, err)
		defer conn.Release()
		logs := captureLogs(t)
		l := startListen(t, busy)
		time.Sleep(100 * time.Millisecond) // dá tempo para listen chegar ao Acquire

		l.cancel()

		requireClosed(t, l.done, "listen never returned")
		require.Empty(t, logs.recorded(), "a shutdown is not a connection error")
	})

	t.Run("before starting", func(t *testing.T) {
		unused := newPool(t, pool, func(*pgxpool.Config) {})
		logs := captureLogs(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		(&TranscodeRunner{pool: unused}).listen(ctx, newWaker())

		require.Zero(t, unused.Stat().AcquireCount()+unused.Stat().CanceledAcquireCount(),
			"no connection may be requested")
		require.Empty(t, logs.recorded())
	})

	// A conexão já chega fechada, então o LISTEN falha. Ela precisa voltar ao
	// pool antes da espera, e não só no fim dela.
	t.Run("while waiting to retry a failed LISTEN", func(t *testing.T) {
		broken := newPool(t, pool, func(c *pgxpool.Config) {
			c.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
				return true, conn.Close(ctx)
			}
		})
		logs := captureLogs(t)
		l := startListen(t, broken)
		requireOneFailedAttempt(t, logs, "ERROR executar LISTEN transcode_jobs")
		waitAcquired(t, broken, 0)

		l.cancel()

		requireClosed(t, l.done, "listen never returned")
		require.Equal(t, []string{"ERROR executar LISTEN transcode_jobs"}, logs.recorded())
	})
}

// Não precisa de banco: nada atende nessa porta, e a conexão é recusada.
func TestListen_StopsWhileWaitingToRetryAFailedConnection(t *testing.T) {
	unreachable, err := pgxpool.New(context.Background(), "postgres://worker@127.0.0.1:1/worker?sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(unreachable.Close)
	logs := captureLogs(t)
	l := startListen(t, unreachable)
	requireOneFailedAttempt(t, logs, "ERROR obter conexão para o LISTEN")

	l.cancel()

	requireClosed(t, l.done, "listen never returned")
	require.Equal(t, []string{"ERROR obter conexão para o LISTEN"}, logs.recorded())
}

// listenRun é uma chamada a listen em outra goroutine. done é fechado quando
// ela termina.
type listenRun struct {
	wake   *waker
	cancel context.CancelFunc
	done   <-chan struct{}
}

// startListen executa listen com as conexões de pool. A limpeza cancela a
// chamada e espera a goroutine terminar.
func startListen(t *testing.T, pool *pgxpool.Pool) listenRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	l := listenRun{wake: newWaker(), cancel: cancel, done: done}
	go func() {
		defer close(done)
		(&TranscodeRunner{pool: pool}).listen(ctx, l.wake)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return l
}

// newPool cria outro pool para o mesmo banco, com a configuração alterada
// por change.
func newPool(t *testing.T, pool *pgxpool.Pool, change func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	config := pool.Config()
	change(config)
	other, err := pgxpool.NewWithConfig(context.Background(), config)
	require.NoError(t, err)
	t.Cleanup(other.Close)
	return other
}

// waitListening espera uma conexão concluir o LISTEN e devolve o pid dela no
// Postgres. Ignora a conexão previous.
func waitListening(t *testing.T, pool *pgxpool.Pool, previous int32) int32 {
	t.Helper()
	var pid int32
	require.Eventually(t, func() bool {
		err := pool.QueryRow(context.Background(), `
			SELECT pid FROM pg_stat_activity
			WHERE query = 'LISTEN transcode_jobs' AND state = 'idle' AND pid <> $1`, previous,
		).Scan(&pid)
		return err == nil
	}, listenTimeout, 10*time.Millisecond, "no connection is listening")
	return pid
}

// waitAcquired espera pool ter exatamente want conexões em uso. Uma conexão
// que caiu só sai da conta um pouco depois de ser devolvida.
func waitAcquired(t *testing.T, pool *pgxpool.Pool, want int32) {
	t.Helper()
	require.Eventually(t, func() bool {
		return pool.Stat().AcquiredConns() == want
	}, listenTimeout, 10*time.Millisecond, "wrong number of connections in use")
}

// requireOneFailedAttempt espera a primeira falha aparecer no log e confere
// que listen não tenta de novo em seguida.
func requireOneFailedAttempt(t *testing.T, logs *logRecorder, want string) {
	t.Helper()
	require.Eventually(t, func() bool {
		return len(logs.recorded()) > 0
	}, listenTimeout, 10*time.Millisecond, "the failure was never logged")
	time.Sleep(300 * time.Millisecond)
	require.Equal(t, []string{want}, logs.recorded(), "listen must wait before retrying")
}

func requireClosed(t *testing.T, ch <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(listenTimeout):
		t.Fatal(message)
	}
}

func requireNotWoken(t *testing.T, woken <-chan struct{}) {
	t.Helper()
	select {
	case <-woken:
		t.Fatal("woken without a notification")
	case <-time.After(100 * time.Millisecond):
	}
}
