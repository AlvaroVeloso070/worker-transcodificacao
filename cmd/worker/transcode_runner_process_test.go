// Testes de processJob do início ao fim: o que cada saída deixa no banco, no
// storage, no disco, no log e nas métricas. O banco é real; o storage, o
// ffprobe e o ffmpeg são simulados, para o teste escolher onde e como cada
// etapa termina. O processamento com o ffmpeg real fica em
// transcode_runner_test.go.
package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

// pipelineStep é uma etapa de processJob que pode falhar ou ser
// interrompida.
type pipelineStep struct {
	name string
	// fail prepara a etapa para falhar sozinha.
	fail func(t *testing.T, h *jobHarness)
	// block prepara a etapa para só terminar quando o contexto dela for
	// cancelado. started diz se ela já começou.
	block func(t *testing.T, h *jobHarness) (started func() bool)

	failureLog     string
	failureMessage string
	abandonedLog   string
}

func pipelineSteps() []pipelineStep {
	return []pipelineStep{
		{
			name: "download",
			// A falha e a espera acontecem no meio do arquivo, quando parte
			// dele já está no disco.
			fail: func(_ *testing.T, h *jobHarness) {
				h.store.wrapBody = func(_ context.Context, body io.Reader) io.Reader {
					return io.MultiReader(body, iotest.ErrReader(errors.New("connection reset")))
				}
			},
			block: func(_ *testing.T, h *jobHarness) func() bool {
				var started atomic.Bool
				h.store.wrapBody = func(ctx context.Context, body io.Reader) io.Reader {
					return io.MultiReader(body, readerFunc(func([]byte) (int, error) {
						started.Store(true)
						<-ctx.Done()
						return 0, ctx.Err()
					}))
				}
				return started.Load
			},
			failureLog:     "ERROR baixar original",
			failureMessage: msgUnprocessable,
			abandonedLog:   "WARN job abandonado: lease perdido",
		},
		{
			name: "probe",
			fail: func(t *testing.T, h *jobHarness) {
				h.stubFFprobe(t, "echo 'moov atom not found' >&2; exit 1")
			},
			block: func(t *testing.T, h *jobHarness) func() bool {
				script, started := h.blockingStub()
				h.stubFFprobe(t, script)
				return started
			},
			failureLog:     "ERROR analisar original",
			failureMessage: msgUnprocessable,
			abandonedLog:   "WARN job abandonado: lease perdido",
		},
		{
			name: "encode",
			fail: func(t *testing.T, h *jobHarness) {
				h.stubFFmpeg(t, "echo 'Conversion failed!' >&2; exit 1")
			},
			block: func(t *testing.T, h *jobHarness) func() bool {
				script, started := h.blockingStub()
				h.stubFFmpeg(t, script)
				return started
			},
			failureLog:     "ERROR codificar",
			failureMessage: msgEncodeFailed,
			abandonedLog:   "WARN job abandonado: lease perdido, codificação cancelada",
		},
	}
}

// Cada etapa pode terminar com uma falha comum, com o desligamento do worker
// ou com a perda do lease, e cada caso trata o job de um jeito: marca a
// falha, devolve à fila ou não toca nele. Em todos, nada é publicado, o
// original fica e o diretório temporário é removido.
func TestProcessJob_StepOutcomes(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	requireNothingWritten := func(t *testing.T, h *jobHarness) {
		t.Helper()
		require.Empty(t, h.store.writes(), "nothing may be published or deleted")
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	}

	// startBlocked só retorna com a etapa em andamento, então a interrupção
	// sempre acontece no meio dela.
	startBlocked := func(t *testing.T, h *jobHarness, step pipelineStep) <-chan struct{} {
		t.Helper()
		started := step.block(t, h)
		done := h.start(t)
		require.Eventually(t, started, 20*time.Second, 5*time.Millisecond, "the step never started")
		require.DirExists(t, h.jobScratchDir())
		return done
	}

	for _, step := range pipelineSteps() {
		t.Run(step.name, func(t *testing.T) {
			t.Run("failure below the attempt limit requeues", func(t *testing.T) {
				h := newJobHarness(t, pool, jobSeed{})
				step.fail(t, h)

				h.run()

				require.Equal(t, requeuedState(1, step.failureMessage), h.state(t))
				require.Equal(t, []string{step.failureLog}, h.logs.recorded())
				h.requireMetrics(t, nil)
				requireNothingWritten(t, h)
			})

			t.Run("failure on the last attempt is terminal", func(t *testing.T) {
				h := newJobHarness(t, pool, jobSeed{attempts: 2})
				step.fail(t, h)

				h.run()

				require.Equal(t, failedState(step.failureMessage), h.state(t))
				require.Equal(t, []string{step.failureLog}, h.logs.recorded())
				h.requireMetrics(t, terminalFailureMetrics(step.failureMessage))
				requireNothingWritten(t, h)
			})

			// O job já está na última tentativa: se a interrupção contasse
			// como falha, ela seria definitiva.
			t.Run("shutdown releases without counting the attempt", func(t *testing.T) {
				h := newJobHarness(t, pool, jobSeed{attempts: 2})
				h.runner.shutdownDrainTimeout = 10 * time.Millisecond
				done := startBlocked(t, h, step)

				h.sigterm()
				waitDone(t, done)

				require.Equal(t, releasedState(2), h.state(t))
				require.Empty(t, h.logs.recorded())
				h.requireMetrics(t, nil)
				requireNothingWritten(t, h)
			})

			t.Run("lost lease leaves the job to its new owner", func(t *testing.T) {
				h := newJobHarness(t, pool, jobSeed{attempts: 1})
				h.runner.heartbeatInterval = 10 * time.Millisecond
				done := startBlocked(t, h, step)

				newOwnerRows := h.takeOver(t)
				waitDone(t, done)

				require.Equal(t, newOwnerRows, h.rows(t), "the new owner's rows must be untouched")
				// O log mostra que o worker nem tentou alterar o job, mesmo que
				// o banco fosse recusar a tentativa.
				require.Equal(t, []string{
					"WARN heartbeat falhou, cancelando o job em andamento",
					step.abandonedLog,
				}, h.logs.recorded())
				h.requireMetrics(t, nil)
				requireNothingWritten(t, h)
			})

			// Depois do SIGTERM, qualquer erro devolve o job à fila, porque
			// classifyJobInterruption só verifica se ctx terminou. O limite de
			// 30s não vence aqui: quem encerra a etapa é a própria falha.
			t.Run("failure during the shutdown drain releases", func(t *testing.T) {
				h := newJobHarness(t, pool, jobSeed{attempts: 2})
				step.fail(t, h)
				h.store.onOp = func(string) error {
					h.sigterm()
					return nil
				}

				h.run()

				require.Equal(t, releasedState(2), h.state(t))
				require.Empty(t, h.logs.recorded())
				h.requireMetrics(t, nil)
				requireNothingWritten(t, h)
			})
		})
	}
}

// Falhas fora das três etapas acima. Todas usam a última tentativa, para a
// mensagem chegar também a media_assets e às métricas.
func TestProcessJob_OtherFailures(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	probeResult := func(json string) func(*testing.T, *jobHarness) {
		return func(t *testing.T, h *jobHarness) {
			h.stubFFprobe(t, "printf '%s' '"+json+"'")
		}
	}

	for _, tc := range []struct {
		name    string
		seed    jobSeed
		arrange func(t *testing.T, h *jobHarness)
		log     string
		message string
	}{
		{
			name: "no video stream",
			arrange: probeResult(`{"streams":[{"codec_type":"audio"}],` +
				`"format":{"duration":"4.6","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`),
			log:     "WARN original sem vídeo",
			message: msgNoVideo,
		},
		{
			// O container é conferido primeiro, então um arquivo recusado
			// nunca recebe a mensagem de arquivo sem vídeo.
			name: "unsupported container without video",
			arrange: probeResult(`{"streams":[{"codec_type":"audio"}],` +
				`"format":{"duration":"4.6","format_name":"hls"}}`),
			log:     "WARN container do original recusado",
			message: msgUnprocessable,
		},
		{
			name:    "probed duration differs from the declared one",
			seed:    jobSeed{declaredSeconds: 10},
			arrange: func(*testing.T, *jobHarness) {}, // o vídeo padrão tem 4,6s
			log:     "WARN duração medida diferente da declarada",
			message: msgUnprocessable,
		},
		{
			name: "scratch directory cannot be created",
			arrange: func(t *testing.T, h *jobHarness) {
				notADir := filepath.Join(t.TempDir(), "arquivo")
				require.NoError(t, os.WriteFile(notADir, nil, 0o644))
				h.runner.scratchDir = notADir
			},
			log:     "ERROR criar diretório temporário",
			message: msgInternalError,
		},
		{
			name: "panic",
			arrange: func(_ *testing.T, h *jobHarness) {
				// Só no download: um panic também na limpeza derrubaria o
				// processo de teste, e o erro não apareceria nas verificações.
				h.store.onOp = func(op string) error {
					if strings.HasPrefix(op, "GET ") {
						panic("storage com defeito")
					}
					return nil
				}
			},
			log:     "ERROR panic durante o job",
			message: msgInternalError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.seed.attempts = 2
			h := newJobHarness(t, pool, tc.seed)
			tc.arrange(t, h)

			h.run()

			require.Equal(t, failedState(tc.message), h.state(t))
			require.Equal(t, []string{tc.log}, h.logs.recorded())
			h.requireMetrics(t, terminalFailureMetrics(tc.message))
			require.Empty(t, h.ffmpegCalls(t), "ffmpeg must never read a source that was refused")
			require.Empty(t, h.store.writes(), "nothing may be published or deleted")
			h.requireSourceKept(t)
			h.requireScratchRemoved(t)
		})
	}
}

// O lease é perdido durante o download, e o heartbeat, de 60s, não percebe
// antes da falha. Ela não pode contar para o novo dono, nem quando ele ainda
// teria outra tentativa, nem quando está na última.
func TestProcessJob_FailureAfterLosingTheJob(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	type failure struct {
		name string
		fail func(t *testing.T, h *jobHarness)
		log  string
	}
	failures := []failure{
		{
			name: "refused source",
			fail: func(t *testing.T, h *jobHarness) {
				h.stubFFprobe(t, `printf '%s' '{"streams":[{"codec_type":"audio"}],`+
					`"format":{"duration":"4.6","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}'`)
			},
			log: "WARN original sem vídeo",
		},
		{
			name: "panic",
			fail: func(_ *testing.T, h *jobHarness) {
				h.store.wrapBody = func(context.Context, io.Reader) io.Reader {
					return readerFunc(func([]byte) (int, error) { panic("storage com defeito") })
				}
			},
			log: "ERROR panic durante o job",
		},
	}
	for _, step := range pipelineSteps() {
		failures = append(failures, failure{step.name, step.fail, step.failureLog})
	}

	for _, tc := range failures {
		for _, newOwner := range []struct {
			name     string
			attempts int // falhas contadas, inclusive a do lease perdido
		}{
			{"with attempts left", 1},
			{"on the last attempt", 2},
		} {
			t.Run(tc.name+"/new owner "+newOwner.name, func(t *testing.T) {
				h := newJobHarness(t, pool, jobSeed{attempts: newOwner.attempts - 1})
				tc.fail(t, h)
				var newOwnerRows string
				h.store.onOp = func(op string) error {
					if op == "GET "+h.sourcePath() {
						newOwnerRows = h.takeOver(t)
					}
					return nil
				}

				h.run()

				require.NotEmpty(t, newOwnerRows, "the job was never taken over")
				require.Equal(t, newOwnerRows, h.rows(t), "the new owner's rows must be untouched")
				h.requireMetrics(t, nil)
				require.Equal(t, []string{
					tc.log,
					"WARN falha não registrada: o job não está mais em execução neste worker",
				}, h.logs.recorded())
				require.Empty(t, h.store.writes(), "nothing may be published or deleted")
				h.requireSourceKept(t)
				h.requireScratchRemoved(t)
			})
		}
	}
}

// Um job concluído continua com o mesmo dono na linha, então só o status
// impede que um panic depois da conclusão desfaça a publicação.
func TestProcessJob_PanicAfterCompletionKeepsTheResult(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	h := newJobHarness(t, testutil.NewDB(t), jobSeed{})
	h.store.onOp = func(op string) error {
		if strings.HasPrefix(op, "DELETE "+harnessIngestBucket+"/") {
			panic("storage com defeito")
		}
		return nil
	}

	h.run()

	require.Equal(t, h.succeededState(), h.state(t))
	h.requireMetrics(t, successMetrics())
	require.Equal(t, []string{
		"ERROR panic durante o job",
		"WARN falha não registrada: o job não está mais em execução neste worker",
	}, h.logs.recorded())
	h.requireScratchRemoved(t)
}

func TestProcessJob_Shutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	t.Run("before the first step releases without downloading", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 2})
		h.sigterm()

		h.run()

		require.Equal(t, releasedState(2), h.state(t))
		require.Empty(t, h.store.recordedOps(), "the source must not even be downloaded")
		require.Empty(t, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireScratchRemoved(t)
	})

	// Nenhuma etapa, do download à publicação, pode usar o contexto do
	// processo: com ele já cancelado, a etapa falharia na hora.
	t.Run("a job that finishes within the drain timeout completes", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{})
		h.store.onOp = func(string) error {
			h.sigterm()
			return nil
		}

		h.run()

		require.Equal(t, h.succeededState(), h.state(t))
		require.Equal(t, []string{"INFO job de transcodificação concluído"}, h.logs.recorded())
		h.requireMetrics(t, successMetrics())
		h.requireScratchRemoved(t)
	})
}

// Da codificação concluída ao fim do job.
func TestProcessJob_Publishing(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	t.Run("clears, uploads, completes and only then deletes the source", func(t *testing.T) {
		// A declarada está dentro da tolerância, e o valor gravado é o medido.
		h := newJobHarness(t, pool, jobSeed{declaredSeconds: 6})
		staleSegment := h.mediaPath("hls/720p30/seg-99999.m4s")
		h.store.objects[staleSegment] = "segmento de uma tentativa anterior"

		// Cada operação leva o estado do job no banco, para mostrar quando ele
		// foi concluído.
		type event struct {
			op       string
			status   string
			progress int
		}
		var events []event
		h.store.onOp = func(op string) error {
			if isWrite(op) {
				e := event{op: op}
				require.NoError(t, pool.QueryRow(context.Background(),
					`SELECT status, progress FROM transcode_jobs WHERE id = $1`, h.job.ID,
				).Scan(&e.status, &e.progress))
				events = append(events, e)
			}
			return nil
		}

		h.run()

		published := []string{
			"mezzanine.mp4",
			"poster.jpg",
			"hls/720p30/init.mp4", "hls/720p30/seg-00000.m4s",
			"hls/480p30/init.mp4", "hls/480p30/seg-00000.m4s",
			"hls/audio/init.mp4", "hls/audio/seg-00000.m4s",
			"hls/720p30/index.m3u8", "hls/480p30/index.m3u8", "hls/audio/index.m3u8",
			"hls/master.m3u8",
		}
		// O progresso gravado é só o primeiro: o segundo chega antes do
		// intervalo mínimo entre gravações.
		want := []event{{"DELETE " + h.mediaPath(""), "running", 52}}
		var wantPaths []string
		for _, relPath := range published {
			want = append(want, event{"PUT " + h.mediaPath(relPath), "running", 52})
			wantPaths = append(wantPaths, h.mediaPath(relPath))
		}
		sourceDir := harnessIngestBucket + "/" + media.IngestPrefixFromSourceKey(h.job.SourceKey)
		want = append(want, event{"DELETE " + sourceDir, "succeeded", 100})
		require.Equal(t, want, events)
		require.ElementsMatch(t, wantPaths, h.store.paths(),
			"only the new files may remain: neither the source nor the stale segment")

		require.Equal(t, h.succeededState(), h.state(t))
		require.Equal(t, []string{"INFO job de transcodificação concluído"}, h.logs.recorded())
		h.requireMetrics(t, successMetrics())
		h.requireScratchRemoved(t)

		var totalBytes int64
		for _, content := range h.store.objects {
			totalBytes += int64(len(content))
		}
		rows, err := pool.Query(context.Background(), `
			SELECT mezzanine_key, mezzanine_bytes, mezzanine_from_source, hls_master_key, poster_key,
			       total_bytes, width, height, fps, duration_seconds, video_codec, audio_track_count
			FROM media_assets WHERE clip_id = $1`, h.job.ClipID)
		require.NoError(t, err)
		asset, err := pgx.CollectExactlyOneRow(rows, pgx.RowToMap)
		require.NoError(t, err)
		require.Equal(t, map[string]any{
			"mezzanine_key":         h.job.StoragePrefix + "mezzanine.mp4",
			"mezzanine_bytes":       int64(len("mezanino")),
			"mezzanine_from_source": true,
			"hls_master_key":        h.job.StoragePrefix + "hls/master.m3u8",
			"poster_key":            h.job.StoragePrefix + "poster.jpg",
			"total_bytes":           totalBytes,
			"width":                 int32(1280),
			"height":                int32(720),
			"fps":                   int32(30),
			"duration_seconds":      int32(5), // 4,6s arredondados
			"video_codec":           "h264",
			"audio_track_count":     int32(2),
		}, asset)

		rows, err = pool.Query(context.Background(), `
			SELECT name, width, height, fps, bandwidth_bps, playlist_key, bytes
			FROM media_renditions WHERE clip_id = $1 ORDER BY height DESC`, h.job.ClipID)
		require.NoError(t, err)
		renditions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[media.RenditionResult])
		require.NoError(t, err)
		renditionBytes := int64(len("init") + len("segmento") + len("playlist"))
		require.Equal(t, []media.RenditionResult{
			{
				Name: "720p30", Width: 1280, Height: 720, FPS: 30, BandwidthBPS: 3_000_000,
				PlaylistKey: h.job.StoragePrefix + "hls/720p30/index.m3u8", Bytes: renditionBytes,
			},
			{
				Name: "480p30", Width: 854, Height: 480, FPS: 30, BandwidthBPS: 1_500_000,
				PlaylistKey: h.job.StoragePrefix + "hls/480p30/index.m3u8", Bytes: renditionBytes,
			},
		}, renditions)
	})

	t.Run("the trim and the user poster reach ffmpeg", func(t *testing.T) {
		trimStart, trimEnd := int32(500), int32(4250)
		h := newJobHarness(t, pool, jobSeed{trimStartMs: &trimStart, trimEndMs: &trimEnd})
		userPoster := harnessIngestBucket + "/" + media.IngestPrefixFromSourceKey(h.job.SourceKey) + "poster.jpg"
		h.store.objects[userPoster] = "capa do usuário"

		h.run()

		require.Equal(t, h.succeededState(), h.state(t))
		calls := h.ffmpegCalls(t)
		require.Len(t, calls, 4, "ladder, two mezzanine candidates and the poster")
		scratch := h.jobScratchDir()
		require.Contains(t, calls[0], "-ss 0.500 -to 4.250 -i "+filepath.Join(scratch, "source.mp4")+" ")
		require.Contains(t, calls[3], "-i "+filepath.Join(scratch, "user-poster.jpg")+" ")
	})

	for _, attempt := range []struct {
		name     string
		attempts int
		want     jobState
		metrics  map[string]float64
	}{
		{"below the attempt limit requeues", 0, requeuedState(1, msgEncodeFailed), nil},
		{"on the last attempt is terminal", 2, failedState(msgEncodeFailed), terminalFailureMetrics(msgEncodeFailed)},
	} {
		t.Run("an upload failure "+attempt.name+" and keeps the source", func(t *testing.T) {
			h := newJobHarness(t, pool, jobSeed{attempts: attempt.attempts})
			poster := "PUT " + h.mediaPath("poster.jpg")
			h.store.onOp = func(op string) error {
				if op == poster {
					return errors.New("storage unavailable")
				}
				return nil
			}

			h.run()

			require.Equal(t, attempt.want, h.state(t))
			require.Equal(t, []string{"ERROR publicar resultado"}, h.logs.recorded())
			h.requireMetrics(t, attempt.metrics)
			require.Equal(t, []string{
				"DELETE " + h.mediaPath(""),
				"PUT " + h.mediaPath("mezzanine.mp4"),
				poster,
			}, h.store.writes(), "the upload must stop at the first error")
			h.requireSourceKept(t)
			h.requireScratchRemoved(t)
		})
	}

	t.Run("failing to delete the source only warns", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{})
		h.store.onOp = func(op string) error {
			if strings.HasPrefix(op, "DELETE "+harnessIngestBucket+"/") {
				return errors.New("storage unavailable")
			}
			return nil
		}

		h.run()

		require.Equal(t, h.succeededState(), h.state(t))
		require.Equal(t, []string{
			"WARN apagar original",
			"INFO job de transcodificação concluído",
		}, h.logs.recorded())
		h.requireMetrics(t, successMetrics())
		h.requireScratchRemoved(t)
	})

	// O lease é perdido na última gravação e o heartbeat ainda não percebeu.
	// Quem protege o novo dono é a conferência feita ao concluir o job. O
	// original precisa ficar, porque o novo dono ainda vai usá-lo.
	t.Run("a job taken over during the upload is not completed", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 1})
		var newOwnerRows string
		h.store.onOp = func(op string) error {
			if op == "PUT "+h.mediaPath("hls/master.m3u8") {
				newOwnerRows = h.takeOver(t)
			}
			return nil
		}

		h.run()

		require.NotEmpty(t, newOwnerRows, "the upload never reached the master playlist")
		require.Equal(t, newOwnerRows, h.rows(t), "the new owner's rows must be untouched")
		require.Equal(t, []string{"ERROR concluir job de transcodificação"}, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})
}

// Perder o lease ou passar do limite do desligamento também interrompe a
// publicação, e nenhum dos dois conta como falha.
func TestProcessJob_PublishingInterruptions(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	t.Run("a job taken over before publishing deletes and uploads nothing", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 1})
		newOwnerMaster := h.mediaPath("hls/master.m3u8")
		var newOwnerRows string
		h.store.onOp = func(op string) error {
			// A consulta da capa é a última operação no storage antes da
			// publicação. O heartbeat, de 60s, não percebe a perda.
			if strings.HasPrefix(op, "STAT ") {
				newOwnerRows = h.takeOver(t)
				h.store.objects[newOwnerMaster] = "playlist do novo dono"
			}
			return nil
		}

		h.run()

		require.NotEmpty(t, newOwnerRows, "the job was never taken over")
		require.Empty(t, h.store.writes(), "nothing may be published or deleted")
		require.Equal(t, "playlist do novo dono", h.store.objects[newOwnerMaster])
		require.Equal(t, newOwnerRows, h.rows(t), "the new owner's rows must be untouched")
		require.Equal(t, []string{
			"WARN gravar progresso do job",
			"WARN job abandonado: lease perdido antes da publicação",
		}, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})

	t.Run("a lease lost during the upload stops it and abandons the job", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 1})
		h.runner.heartbeatInterval = 10 * time.Millisecond
		poster := h.mediaPath("poster.jpg")
		var newOwnerRows string
		h.store.onOp = func(op string) error {
			if op == "PUT "+poster {
				waitGoroutine(t, "heartbeatLoop", 1)
				newOwnerRows = h.takeOver(t)
				h.store.objects[poster] = "capa do novo dono"
				waitGoroutine(t, "heartbeatLoop", 0)
			}
			return nil
		}

		h.run()

		require.NotEmpty(t, newOwnerRows, "the upload never reached the poster")
		require.Equal(t, []string{
			"DELETE " + h.mediaPath(""),
			"PUT " + h.mediaPath("mezzanine.mp4"),
			"PUT " + poster,
		}, h.store.writes(), "the upload must stop once the lease is lost")
		require.Equal(t, "capa do novo dono", h.store.objects[poster], "the interrupted upload must not go through")
		require.Equal(t, newOwnerRows, h.rows(t), "the new owner's rows must be untouched")
		require.Equal(t, []string{
			"WARN heartbeat falhou, cancelando o job em andamento",
			"WARN job abandonado: lease perdido, publicação interrompida",
		}, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})

	// Sem essa ordem, o worker tentaria devolver à fila um job de outro. O
	// banco recusaria, mas o log mostraria um erro que não existe.
	t.Run("a job lost before publishing is abandoned even during the shutdown drain", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 1})
		var newOwnerRows string
		h.store.onOp = func(op string) error {
			if strings.HasPrefix(op, "STAT ") {
				newOwnerRows = h.takeOver(t)
				h.sigterm()
			}
			return nil
		}

		h.run()

		require.NotEmpty(t, newOwnerRows, "the job was never taken over")
		require.Equal(t, newOwnerRows, h.rows(t), "the new owner's rows must be untouched")
		require.Equal(t, []string{
			"WARN gravar progresso do job",
			"WARN job abandonado: lease perdido antes da publicação",
		}, h.logs.recorded())
		require.Empty(t, h.store.writes(), "nothing may be published or deleted")
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})

	// Como nas outras etapas, qualquer erro depois do SIGTERM devolve o job à
	// fila, mesmo antes do limite, que aqui é de 30s.
	t.Run("an upload failure during the shutdown drain releases", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 2})
		poster := "PUT " + h.mediaPath("poster.jpg")
		h.store.onOp = func(op string) error {
			if op == poster {
				h.sigterm()
				return errors.New("storage unavailable")
			}
			return nil
		}

		h.run()

		require.Equal(t, releasedState(2), h.state(t))
		require.Empty(t, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})

	// O job já está na última tentativa: se a interrupção contasse como
	// falha, ela seria definitiva.
	t.Run("a drain timeout during the upload releases without counting the attempt", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 2})
		h.runner.shutdownDrainTimeout = 10 * time.Millisecond
		poster := "PUT " + h.mediaPath("poster.jpg")
		h.store.onOp = func(op string) error {
			if op == poster {
				waitGoroutine(t, "shutdownWatcher", 1)
				h.sigterm()
				waitGoroutine(t, "shutdownWatcher", 0)
			}
			return nil
		}

		h.run()

		require.Equal(t, releasedState(2), h.state(t))
		require.Equal(t, []string{
			"DELETE " + h.mediaPath(""),
			"PUT " + h.mediaPath("mezzanine.mp4"),
			poster,
		}, h.store.writes(), "the upload must stop at the drain timeout")
		require.Empty(t, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})

	t.Run("a lease lost while clearing the destination deletes nothing and abandons the job", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 1})
		h.runner.heartbeatInterval = 10 * time.Millisecond
		clearDestination := "DELETE " + h.mediaPath("")
		oldSegment := h.mediaPath("hls/720p30/seg-99999.m4s")
		newOwnerMezzanine := h.mediaPath("mezzanine.mp4")
		h.store.objects[oldSegment] = "segmento de uma tentativa anterior"
		var newOwnerRows string
		h.store.onOp = func(op string) error {
			if op == clearDestination {
				waitGoroutine(t, "heartbeatLoop", 1)
				newOwnerRows = h.takeOver(t)
				h.store.objects[newOwnerMezzanine] = "mezanino do novo dono"
				waitGoroutine(t, "heartbeatLoop", 0)
			}
			return nil
		}

		h.run()

		require.NotEmpty(t, newOwnerRows, "the worker never tried to clear the destination")
		require.Equal(t, "mezanino do novo dono", h.store.objects[newOwnerMezzanine], "the interrupted clearing must not go through")
		require.Equal(t, "segmento de uma tentativa anterior", h.store.objects[oldSegment], "the interrupted clearing must not go through")
		require.Equal(t, []string{clearDestination}, h.store.writes(), "nothing may be uploaded")
		require.Equal(t, newOwnerRows, h.rows(t), "the new owner's rows must be untouched")
		require.Equal(t, []string{
			"WARN heartbeat falhou, cancelando o job em andamento",
			"WARN job abandonado: lease perdido, publicação interrompida",
		}, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})

	t.Run("a drain timeout while clearing the destination deletes nothing and releases", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 2})
		h.runner.shutdownDrainTimeout = 10 * time.Millisecond
		clearDestination := "DELETE " + h.mediaPath("")
		oldSegment := h.mediaPath("hls/720p30/seg-99999.m4s")
		h.store.objects[oldSegment] = "segmento de uma tentativa anterior"
		h.store.onOp = func(op string) error {
			if op == clearDestination {
				waitGoroutine(t, "shutdownWatcher", 1)
				h.sigterm()
				waitGoroutine(t, "shutdownWatcher", 0)
			}
			return nil
		}

		h.run()

		require.Equal(t, "segmento de uma tentativa anterior", h.store.objects[oldSegment], "the interrupted clearing must not go through")
		require.Equal(t, []string{clearDestination}, h.store.writes(), "nothing may be uploaded")
		require.Equal(t, releasedState(2), h.state(t))
		require.Empty(t, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})

	// O limite vence com a conferência em andamento. O heartbeat periódico, de
	// 60s, não chega a rodar, então a única renovação é a da conferência. Ela
	// continua no banco com o contexto que recebeu: se não fosse jobCtx, ela
	// daria certo, e o worker ainda tentaria limpar o destino.
	t.Run("a drain timeout during the owner check cancels it and releases", func(t *testing.T) {
		h := newJobHarness(t, pool, jobSeed{attempts: 2})
		h.runner.shutdownDrainTimeout = 10 * time.Millisecond
		var checks int
		var checkCause error
		repo := heartbeatHookRepo{
			Repository: media.NewPostgresRepository(pool),
			onHeartbeat: func(ctx context.Context) {
				checks++
				waitGoroutine(t, "shutdownWatcher", 1)
				h.sigterm()
				waitGoroutine(t, "shutdownWatcher", 0)
				checkCause = context.Cause(ctx)
			},
		}
		h.runner.media = media.NewService(repo, h.store, media.ServiceConfig{TranscodeLeaseDuration: 30 * time.Minute})

		h.run()

		require.Equal(t, 1, checks, "the owner check must run exactly once")
		require.ErrorIs(t, checkCause, errShutdownDrainExpired, "the owner check must use jobCtx")
		require.Empty(t, h.store.writes(), "the worker must not even try to clear the destination")
		require.Equal(t, releasedState(2), h.state(t))
		require.Empty(t, h.logs.recorded())
		h.requireMetrics(t, nil)
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	})

	for _, attempt := range []struct {
		name     string
		attempts int
		want     jobState
		metrics  map[string]float64
	}{
		{"below the attempt limit requeues", 0, requeuedState(1, msgEncodeFailed), nil},
		{"on the last attempt is terminal", 2, failedState(msgEncodeFailed), terminalFailureMetrics(msgEncodeFailed)},
	} {
		t.Run("failing to clear the destination "+attempt.name+" and uploads nothing", func(t *testing.T) {
			h := newJobHarness(t, pool, jobSeed{attempts: attempt.attempts})
			clearDestination := "DELETE " + h.mediaPath("")
			h.store.onOp = func(op string) error {
				if op == clearDestination {
					return errors.New("storage unavailable")
				}
				return nil
			}

			h.run()

			require.Equal(t, []string{clearDestination}, h.store.writes(), "nothing may be published over old files")
			require.Equal(t, attempt.want, h.state(t))
			require.Equal(t, []string{"ERROR publicar resultado"}, h.logs.recorded())
			h.requireMetrics(t, attempt.metrics)
			h.requireSourceKept(t)
			h.requireScratchRemoved(t)
		})
	}
}

// Um erro do banco ao conferir o dono não prova nada: o job ainda pode ser
// deste worker ou já ser de outro. Na dúvida, nada é apagado nem publicado.
func TestProcessJob_OwnerCheckDatabaseError(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	pool := testutil.NewDB(t)

	newHarness := func(t *testing.T, attempts int, failErr error) *jobHarness {
		t.Helper()
		h := newJobHarness(t, pool, jobSeed{attempts: attempts})
		repo := failingRepo{Repository: media.NewPostgresRepository(pool), failErr: failErr}
		h.runner.media = media.NewService(repo, h.store, media.ServiceConfig{})
		return h
	}
	requireNothingWritten := func(t *testing.T, h *jobHarness) {
		t.Helper()
		require.Empty(t, h.store.writes(), "nothing may be published or deleted")
		h.requireSourceKept(t)
		h.requireScratchRemoved(t)
	}

	for _, attempt := range []struct {
		name     string
		attempts int
		want     jobState
		metrics  map[string]float64
	}{
		{"below the attempt limit requeues", 0, requeuedState(1, msgEncodeFailed), nil},
		{"on the last attempt is terminal", 2, failedState(msgEncodeFailed), terminalFailureMetrics(msgEncodeFailed)},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			h := newHarness(t, attempt.attempts, nil)

			h.run()

			require.Equal(t, attempt.want, h.state(t))
			require.Equal(t, []string{"ERROR publicar resultado"}, h.logs.recorded())
			h.requireMetrics(t, attempt.metrics)
			requireNothingWritten(t, h)
		})
	}

	// O job fica como estava, e o reaper o recupera quando o lease vencer.
	t.Run("with the database still down leaves the job to the reaper", func(t *testing.T) {
		h := newHarness(t, 2, errors.New("database unavailable"))

		h.run()

		require.Equal(t, jobState{
			job: "running", attempts: 2, lockedBy: h.runner.id, hasLease: true, lastError: previousError,
			asset: "transcoding", clip: "uploading",
		}, h.state(t))
		require.Equal(t, []string{
			"ERROR publicar resultado",
			"ERROR registrar falha do job",
		}, h.logs.recorded())
		h.requireMetrics(t, nil)
		requireNothingWritten(t, h)
	})

	t.Run("during the shutdown drain releases", func(t *testing.T) {
		h := newHarness(t, 2, nil)
		h.store.onOp = func(string) error {
			h.sigterm()
			return nil
		}

		h.run()

		require.Equal(t, releasedState(2), h.state(t))
		require.Empty(t, h.logs.recorded())
		h.requireMetrics(t, nil)
		requireNothingWritten(t, h)
	})
}
