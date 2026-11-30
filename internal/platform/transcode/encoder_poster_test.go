package transcode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// Confere os argumentos de reencodeUserPoster, sem executar o ffmpeg.
func TestBuildPosterReencodeArgs(t *testing.T) {
	t.Parallel()

	got := buildPosterReencodeArgs("/scratch/user-poster.jpg", "/scratch/out/poster.jpg", 1920, 1080)

	want := []string{
		"-hide_banner", "-nostdin", "-y",
		"-i", "/scratch/user-poster.jpg",
		"-vf", "scale=w=1920:h=1080:force_original_aspect_ratio=decrease:force_divisible_by=2",
		"-frames:v", "1", "-update", "1", "-q:v", "2",
		"/scratch/out/poster.jpg",
	}
	require.Equal(t, want, got)
}

// As dimensões precisam vir de EncodeParams.SourceWidth e SourceHeight, e
// não ser fixas.
func TestBuildPosterReencodeArgs_ScalesToTheSourceDimensions(t *testing.T) {
	t.Parallel()

	got := buildPosterReencodeArgs("in.jpg", "out.jpg", 854, 480)

	require.Contains(t, got, "-vf")
	idx := indexOf(t, got, "-vf")
	require.Equal(t, "scale=w=854:h=480:force_original_aspect_ratio=decrease:force_divisible_by=2", got[idx+1])
	require.Contains(t, got, "-q:v")
	qIdx := indexOf(t, got, "-q:v")
	require.Equal(t, "2", got[qIdx+1])
}

// posterFixtureMP4 repete fixtureMP4, de prober_test.go. Este arquivo fica
// no pacote transcode, para testar métodos internos, e não pode importar o
// pacote transcode_test.
const posterFixtureMP4 = "testdata/sample.mp4" // 5s, 1280x720, 30 fps

// genLavfiJPEG gera um JPEG sintético com o testsrc do ffmpeg, sem precisar
// decodificar um vídeo.
func genLavfiJPEG(t *testing.T, ffmpegPath, dest string, width, height int) {
	t.Helper()
	size := strconv.Itoa(width) + "x" + strconv.Itoa(height)
	cmd := exec.Command(ffmpegPath, //nolint:gosec
		"-hide_banner", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size="+size+":rate=1",
		"-frames:v", "1", "-update", "1", dest,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "generate lavfi test JPEG: %s", out)
}

func probeDimensions(t *testing.T, ffprobePath, path string) (width, height int32) {
	t.Helper()
	prober := NewProber(ffprobePath)
	probe, err := prober.Probe(context.Background(), path)
	require.NoError(t, err)
	return probe.Width, probe.Height
}

// Uma capa válida precisa ser recodificada, nunca copiada, e ajustada às
// dimensões do vídeo.
func TestEncoder_Poster_UserPosterPresent_ReencodesAndIsUsed(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	ffmpegPath := envOr("WORKER_TEST_FFMPEG_PATH", "ffmpeg")
	ffprobePath := envOr("WORKER_TEST_FFPROBE_PATH", "ffprobe")

	dir := t.TempDir()
	userPoster := filepath.Join(dir, "user-poster.jpg")
	// A resolução é diferente da do vídeo, com a mesma proporção, para
	// mostrar que a imagem foi mesmo redimensionada.
	genLavfiJPEG(t, ffmpegPath, userPoster, 640, 360)
	userBytes, err := os.ReadFile(userPoster)
	require.NoError(t, err)

	outputDir := filepath.Join(dir, "out")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))

	e := NewEncoder(ffmpegPath)
	relPath, fromUser, err := e.poster(context.Background(), EncodeParams{
		OutputDir:      outputDir,
		UserPosterPath: userPoster,
		SourceWidth:    1280,
		SourceHeight:   720,
		InputPath:      posterFixtureMP4, // só extractPoster usaria; não pode ser lido neste caso
	})

	require.NoError(t, err)
	require.True(t, fromUser, "a valid user poster must win over the automatic frame")
	require.Equal(t, "poster.jpg", relPath)

	outPath := filepath.Join(outputDir, relPath)
	require.FileExists(t, outPath)
	outBytes, err := os.ReadFile(outPath)
	require.NoError(t, err)
	require.NotEqual(t, userBytes, outBytes, "the published poster must be a re-encode, never a byte-for-byte copy")

	width, height := probeDimensions(t, ffprobePath, outPath)
	require.EqualValues(t, 1280, width, "re-encoded poster must be scaled to the source's own width")
	require.EqualValues(t, 720, height, "re-encoded poster must be scaled to the source's own height")
}

// Sem capa escolhida, o caso mais comum, usa o quadro de extractPoster.
func TestEncoder_Poster_NoUserPoster_FallsBackToExtractPoster(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	ffmpegPath := envOr("WORKER_TEST_FFMPEG_PATH", "ffmpeg")
	ffprobePath := envOr("WORKER_TEST_FFPROBE_PATH", "ffprobe")

	prober := NewProber(ffprobePath)
	probe, err := prober.Probe(context.Background(), posterFixtureMP4)
	require.NoError(t, err)

	outputDir := t.TempDir()
	e := NewEncoder(ffmpegPath)
	relPath, fromUser, err := e.poster(context.Background(), EncodeParams{
		OutputDir:             outputDir,
		InputPath:             posterFixtureMP4,
		SourceDurationSeconds: probe.DurationSeconds,
		SourceWidth:           probe.Width,
		SourceHeight:          probe.Height,
		// UserPosterPath fica vazio.
	})

	require.NoError(t, err)
	require.False(t, fromUser)
	require.Equal(t, "poster.jpg", relPath)
	require.FileExists(t, filepath.Join(outputDir, relPath))
}

// Se o ffmpeg não conseguir ler a capa escolhida, o job não pode falhar: usa
// o quadro de extractPoster.
func TestEncoder_Poster_CorruptUserPoster_FallsBackToExtractPoster(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	ffmpegPath := envOr("WORKER_TEST_FFMPEG_PATH", "ffmpeg")
	ffprobePath := envOr("WORKER_TEST_FFPROBE_PATH", "ffprobe")

	prober := NewProber(ffprobePath)
	probe, err := prober.Probe(context.Background(), posterFixtureMP4)
	require.NoError(t, err)

	dir := t.TempDir()
	corruptPoster := filepath.Join(dir, "corrupt-poster.jpg")
	require.NoError(t, os.WriteFile(corruptPoster, []byte("this is not a jpeg"), 0o644))

	outputDir := filepath.Join(dir, "out")
	require.NoError(t, os.MkdirAll(outputDir, 0o755))

	e := NewEncoder(ffmpegPath)
	relPath, fromUser, err := e.poster(context.Background(), EncodeParams{
		OutputDir:             outputDir,
		UserPosterPath:        corruptPoster,
		InputPath:             posterFixtureMP4,
		SourceDurationSeconds: probe.DurationSeconds,
		SourceWidth:           probe.Width,
		SourceHeight:          probe.Height,
	})

	require.NoError(t, err, "a corrupt user poster must not fail the job — extractPoster takes over")
	require.False(t, fromUser)
	require.Equal(t, "poster.jpg", relPath)
	require.FileExists(t, filepath.Join(outputDir, relPath))
}
