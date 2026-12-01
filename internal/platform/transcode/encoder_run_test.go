package transcode

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ffmpegCall descreve uma das funções que executam o ffmpeg e guardam o que
// ele escreve em stderr. Os caminhos são fictícios: o ffmpeg simulado nunca
// os abre.
type ffmpegCall struct {
	name string
	// run devolve também o caminho da capa; nas funções de remux, que só
	// devolvem erro, ele fica vazio.
	run        func(ctx context.Context, e *Encoder) (string, error)
	wantResult string
	// wantPrefix é o texto que a função põe antes do erro do comando.
	wantPrefix string
	wantArgs   []string
}

func ffmpegCalls() []ffmpegCall {
	p := EncodeParams{
		InputPath:             "/entrada/video.mkv",
		OutputDir:             "/saida",
		SourceDurationSeconds: 50,
		SourceWidth:           1280,
		SourceHeight:          720,
		AudioTracks:           2,
		UserPosterPath:        "/entrada/capa.png",
	}
	variants := []Variant{{Name: "720p30", Height: 720}, {Name: "480p30", Height: 480}}

	return []ffmpegCall{
		{
			name: "remuxVariantWithAudio",
			run: func(ctx context.Context, e *Encoder) (string, error) {
				return "", e.remuxVariantWithAudio(ctx, "/saida/hls", variants, variants[1], "/saida/mezanino.mp4")
			},
			wantArgs: []string{
				"-hide_banner", "-nostdin", "-y",
				"-i", "/saida/hls/master.m3u8",
				"-map", "0:v:1", "-map", "0:a:0",
				"-c", "copy", "-movflags", "+faststart", "/saida/mezanino.mp4",
			},
		},
		{
			name: "remux",
			run: func(ctx context.Context, e *Encoder) (string, error) {
				return "", e.remux(ctx, p.InputPath, "/saida/mezanino.mp4")
			},
			wantArgs: []string{
				"-hide_banner", "-nostdin", "-y",
				"-i", "/entrada/video.mkv",
				"-c", "copy", "-movflags", "+faststart", "/saida/mezanino.mp4",
			},
		},
		{
			name: "remuxSourceWithMixedAudio",
			run: func(ctx context.Context, e *Encoder) (string, error) {
				return "", e.remuxSourceWithMixedAudio(ctx, p, "/saida/mezanino.mp4")
			},
			wantArgs: []string{
				"-hide_banner", "-nostdin", "-y",
				"-i", "/entrada/video.mkv",
				"-filter_complex", "[0:a:0]aformat=sample_fmts=fltp:sample_rates=48000:channel_layouts=stereo[a0];" +
					"[0:a:1]aformat=sample_fmts=fltp:sample_rates=48000:channel_layouts=stereo[a1];" +
					"[a0][a1]amix=inputs=2:duration=longest:dropout_transition=0:normalize=0,alimiter=limit=0.891[aout]",
				"-map", "0:v:0", "-c:v", "copy",
				"-map", "[aout]", "-c:a", "aac", "-b:a", "128k", "-ac", "2",
				"-movflags", "+faststart", "/saida/mezanino.mp4",
			},
		},
		{
			name: "reencodeUserPoster",
			run: func(ctx context.Context, e *Encoder) (string, error) {
				return e.reencodeUserPoster(ctx, p)
			},
			wantResult: "poster.jpg",
			wantPrefix: "reencode user poster: ",
			wantArgs: []string{
				"-hide_banner", "-nostdin", "-y",
				"-i", "/entrada/capa.png",
				"-vf", "scale=w=1280:h=720:force_original_aspect_ratio=decrease:force_divisible_by=2",
				"-frames:v", "1", "-update", "1", "-q:v", "2", "/saida/poster.jpg",
			},
		},
		{
			name: "extractPoster",
			run: func(ctx context.Context, e *Encoder) (string, error) {
				return e.extractPoster(ctx, p)
			},
			wantResult: "poster.jpg",
			wantPrefix: "extract poster: ",
			wantArgs: []string{
				"-hide_banner", "-nostdin", "-y",
				"-ss", "5.000", "-i", "/entrada/video.mkv",
				"-frames:v", "1", "-update", "1", "-q:v", "2", "/saida/poster.jpg",
			},
		},
	}
}

// stubFFmpeg cria um script que substitui o ffmpeg e devolve o caminho dele.
// No script, "$0" é esse mesmo caminho. Os testes que o usam não chamam
// t.Parallel: um processo iniciado por outro teste durante a gravação do
// script poderia impedir a execução dele ("text file busy").
func stubFFmpeg(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffmpeg")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755))
	return path
}

func TestEncoder_FFmpegCalls_UseExpectedArgsAndWorkingDirectory(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)
	wd, err = filepath.EvalSymlinks(wd)
	require.NoError(t, err)

	for _, call := range ffmpegCalls() {
		t.Run(call.name, func(t *testing.T) {
			ffmpeg := stubFFmpeg(t, `{ pwd -P; printf '%s\n' "$@"; } > "$0.log"`+"\n")

			result, err := call.run(context.Background(), NewEncoder(ffmpeg))

			require.NoError(t, err)
			require.Equal(t, call.wantResult, result)
			log, err := os.ReadFile(ffmpeg + ".log")
			require.NoError(t, err)
			lines := strings.Split(strings.TrimSuffix(string(log), "\n"), "\n")
			require.Equal(t, wd, lines[0], "o comando roda no diretório do próprio processo")
			require.Equal(t, call.wantArgs, lines[1:])
		})
	}
}

func TestEncoder_FFmpegCalls_FailureReportsTrimmedStderr(t *testing.T) {
	tests := []struct {
		name, script, wantText string
	}{
		{
			name: "com texto em stderr",
			script: `echo "isto vai para stdout"
printf '\n  primeira linha\n  segunda linha \t\n\n' >&2
exit 3
`,
			wantText: "exit status 3: primeira linha\n  segunda linha",
		},
		{
			name:     "sem texto em stderr",
			script:   "exit 3\n",
			wantText: "exit status 3: ",
		},
	}

	for _, call := range ffmpegCalls() {
		for _, tt := range tests {
			t.Run(call.name+"/"+tt.name, func(t *testing.T) {
				result, err := call.run(context.Background(), NewEncoder(stubFFmpeg(t, tt.script)))

				require.EqualError(t, err, call.wantPrefix+tt.wantText)
				require.Empty(t, result)
				var exitErr *exec.ExitError
				require.ErrorAs(t, err, &exitErr)
				require.Equal(t, 3, exitErr.ExitCode())
			})
		}
	}
}

// Se o ffmpeg nem chega a iniciar, o erro não é um *exec.ExitError.
func TestEncoder_FFmpegCalls_MissingBinary(t *testing.T) {
	for _, call := range ffmpegCalls() {
		t.Run(call.name, func(t *testing.T) {
			missing := filepath.Join(t.TempDir(), "ffmpeg")

			result, err := call.run(context.Background(), NewEncoder(missing))

			require.EqualError(t, err, call.wantPrefix+"fork/exec "+missing+": no such file or directory: ")
			require.Empty(t, result)
			require.ErrorIs(t, err, fs.ErrNotExist)
			var exitErr *exec.ExitError
			require.False(t, errors.As(err, &exitErr))
		})
	}
}

// Com o contexto já cancelado, o ffmpeg não chega a ser executado, e o erro
// é o do contexto.
func TestEncoder_FFmpegCalls_ContextCanceledBeforeStart(t *testing.T) {
	for _, call := range ffmpegCalls() {
		t.Run(call.name, func(t *testing.T) {
			ffmpeg := stubFFmpeg(t, `: > "$0.started"`+"\n")
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			result, err := call.run(ctx, NewEncoder(ffmpeg))

			require.EqualError(t, err, call.wantPrefix+"context canceled: ")
			require.Empty(t, result)
			require.ErrorIs(t, err, context.Canceled)
			require.NoFileExists(t, ffmpeg+".started")
		})
	}
}

// Cancelar durante a execução encerra o ffmpeg. O erro é o do processo
// encerrado, e não o do contexto, e mantém o que já estava em stderr.
func TestEncoder_FFmpegCalls_ContextCanceledWhileRunning(t *testing.T) {
	for _, call := range ffmpegCalls() {
		t.Run(call.name, func(t *testing.T) {
			// O exec faz o sleep substituir o sh. Sem ele, o sleep continuaria
			// vivo, com stderr aberto, e a função só terminaria junto com ele.
			ffmpeg := stubFFmpeg(t, `echo "  antes do cancelamento" >&2
: > "$0.started"
exec sleep 60
`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			type outcome struct {
				result string
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := call.run(ctx, NewEncoder(ffmpeg))
				done <- outcome{result, err}
			}()
			require.Eventually(t, func() bool {
				_, err := os.Stat(ffmpeg + ".started")
				return err == nil
			}, 10*time.Second, 5*time.Millisecond, "o ffmpeg simulado não iniciou")
			cancel()

			select {
			case got := <-done:
				require.EqualError(t, got.err, call.wantPrefix+"signal: killed: antes do cancelamento")
				require.Empty(t, got.result)
				var exitErr *exec.ExitError
				require.ErrorAs(t, got.err, &exitErr)
				require.NotErrorIs(t, got.err, context.Canceled)
			case <-time.After(10 * time.Second):
				t.Fatal("o cancelamento não encerrou o ffmpeg simulado")
			}
		})
	}
}
