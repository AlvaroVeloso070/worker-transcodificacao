// Funções auxiliares do runner que não dependem do estado dele.
package main

import (
	"context"
	"log/slog"
	"time"

	"golang.org/x/sys/unix"
)

// watchShutdown aplica o drainTimeout. Enquanto o processo não recebe o
// SIGTERM (ctx), não faz nada. Depois dele, dá ao job esse tempo para
// terminar sozinho e então cancela jobCtx. Retorna assim que jobCtx termina
// por qualquer outro motivo, então nunca dura mais que o job.
func watchShutdown(ctx, jobCtx context.Context, cancelJob context.CancelCauseFunc, drainTimeout time.Duration) {
	select {
	case <-jobCtx.Done():
		return
	case <-ctx.Done():
	}
	select {
	case <-jobCtx.Done():
	case <-time.After(drainTimeout):
		cancelJob(errShutdownDrainExpired)
	}
}

// scratchSpaceAvailable confere o espaço livre em dir antes de pegar um job.
// Se a consulta falhar, devolve true: um erro passageiro do sistema de
// arquivos não deve parar a fila inteira.
func scratchSpaceAvailable(dir string, minFreeBytes int64) bool {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		slog.Warn("consultar espaço do diretório temporário", "error", err, "dir", dir)
		return true
	}
	free := int64(stat.Bavail) * int64(stat.Bsize) //nolint:unconvert
	return free >= minFreeBytes
}
