package transcode_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

// testFFmpegPath e testFFprobePath permitem trocar os executáveis dos testes
// com WORKER_TEST_FFMPEG_PATH e WORKER_TEST_FFPROBE_PATH, sem afetar as
// variáveis de produção. Por padrão, usam os do PATH.
func testFFmpegPath() string {
	if p := os.Getenv("WORKER_TEST_FFMPEG_PATH"); p != "" {
		return p
	}
	return "ffmpeg"
}

func testFFprobePath() string {
	if p := os.Getenv("WORKER_TEST_FFPROBE_PATH"); p != "" {
		return p
	}
	return "ffprobe"
}

const fixtureMP4 = "testdata/sample.mp4" // 5s, 1280x720, 30 fps; scripts/gerar-fixtures.sh gera o arquivo.

// requireEncoder pula o teste se o ffmpeg não tiver o codificador name (por
// exemplo, "libsvtav1").
func requireEncoder(t *testing.T, name string) {
	t.Helper()
	out, err := exec.Command(testFFmpegPath(), "-hide_banner", "-encoders").CombinedOutput()
	if err != nil || !strings.Contains(string(out), name) {
		t.Skipf("skipping: %s has no %s encoder", testFFmpegPath(), name)
	}
}

func TestProber_Probe_ReadsTheFixture(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	prober := transcode.NewProber(testFFprobePath())

	probe, err := prober.Probe(context.Background(), fixtureMP4)

	require.NoError(t, err)
	require.True(t, probe.HasVideo)
	require.InDelta(t, 5.0, probe.DurationSeconds, 0.5)
	require.EqualValues(t, 1280, probe.Width)
	require.EqualValues(t, 720, probe.Height)
	require.EqualValues(t, 30, probe.FPS)
	require.EqualValues(t, 1, probe.AudioTracks)
}

// Todas as faixas de áudio precisam ser contadas, porque esse número define
// o que buildAudioFilter faz.
func TestProber_Probe_TwoAudioTracks_CountsBoth(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	prober := transcode.NewProber(testFFprobePath())

	probe, err := prober.Probe(context.Background(), "testdata/two-track-silent-then-tone.mp4")

	require.NoError(t, err)
	require.True(t, probe.HasVideo)
	require.EqualValues(t, 2, probe.AudioTracks)
}

func TestProber_Probe_AudioOnlyFile_HasNoVideo(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	prober := transcode.NewProber(testFFprobePath())

	probe, err := prober.Probe(context.Background(), "testdata/audio-only.m4a")

	require.NoError(t, err, "a file that ffprobe can read but has no video stream is not itself an error")
	require.False(t, probe.HasVideo, "a falta de vídeo não pode ser confundida com uma falha do ffprobe")
}

func TestProber_Probe_MissingFile_ReturnsError(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	prober := transcode.NewProber(testFFprobePath())

	_, err := prober.Probe(context.Background(), "testdata/does-not-exist.mp4")

	require.Error(t, err)
}

// hlsPlaylistPointingAt cria uma playlist HLS cujo único segmento é o
// arquivo target. O leitor de HLS do ffmpeg abriria qualquer arquivo local
// indicado nela.
func hlsPlaylistPointingAt(t *testing.T, target string) string {
	t.Helper()
	abs, err := filepath.Abs(target)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "source.m3u8")
	playlist := "#EXTM3U\n#EXT-X-TARGETDURATION:5\n#EXTINF:5,\n" + abs + "\n#EXT-X-ENDLIST\n"
	require.NoError(t, os.WriteFile(path, []byte(playlist), 0o600))
	return path
}

func TestCheckSourceContainer_HLSPlaylist_IsRejected(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	probe, err := transcode.NewProber(testFFprobePath()).Probe(context.Background(), hlsPlaylistPointingAt(t, fixtureMP4))
	require.NoError(t, err, "ffprobe reads the playlist and the local file it names — which is exactly the problem")
	require.Equal(t, "hls", probe.Container)

	require.ErrorIs(t, transcode.CheckSourceContainer(probe), transcode.ErrUnsupportedContainer)
}

func TestCheckSourceContainer_MP4_IsAccepted(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	probe, err := transcode.NewProber(testFFprobePath()).Probe(context.Background(), fixtureMP4)
	require.NoError(t, err)

	require.NoError(t, transcode.CheckSourceContainer(probe))
}

// O formato mkv também precisa ser aceito.
func TestCheckSourceContainer_Matroska_IsAccepted(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	mkv := filepath.Join(t.TempDir(), "source.mkv")
	out, err := exec.Command(testFFmpegPath(), "-hide_banner", "-nostdin", "-y",
		"-i", fixtureMP4, "-c", "copy", mkv).CombinedOutput()
	require.NoError(t, err, string(out))

	probe, err := transcode.NewProber(testFFprobePath()).Probe(context.Background(), mkv)
	require.NoError(t, err)

	require.NoError(t, transcode.CheckSourceContainer(probe))
}

func TestCheckSourceContainer_Empty_IsRejected(t *testing.T) {
	t.Parallel()

	require.ErrorIs(t, transcode.CheckSourceContainer(transcode.Probe{}), transcode.ErrUnsupportedContainer)
}
