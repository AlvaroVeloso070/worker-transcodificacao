package transcode_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

// Os dois arquivos têm as mesmas faixas, uma em silêncio e outra com som, em
// ordens opostas. Usar só a primeira faixa deixaria um deles sem som. O
// resultado precisa ter som nos dois, o que mostra que as faixas foram
// misturadas.
func TestEncoder_Encode_TwoAudioTracks_NeitherTrackDropped(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	fixtures := []string{
		"testdata/two-track-silent-then-tone.mp4",
		"testdata/two-track-tone-then-silent.mp4",
	}

	for _, fixture := range fixtures {
		t.Run(fixture, func(t *testing.T) {
			prober := transcode.NewProber(testFFprobePath())
			probe, err := prober.Probe(context.Background(), fixture)
			require.NoError(t, err)
			require.EqualValues(t, 2, probe.AudioTracks)

			outputDir := t.TempDir()
			encoder := transcode.NewEncoder(testFFmpegPath())
			result, err := encoder.Encode(context.Background(), transcode.EncodeParams{
				InputPath:             fixture,
				OutputDir:             outputDir,
				Variants:              twoTierLadder(),
				SourceDurationSeconds: probe.DurationSeconds,
				SourceWidth:           probe.Width,
				SourceHeight:          probe.Height,
				AudioTracks:           probe.AudioTracks,
			})
			require.NoError(t, err)

			// O mezanino pode vir da variante HLS ou do original. Os dois
			// precisam ter a mistura, então não importa qual foi escolhido.
			mezzaninePath := filepath.Join(outputDir, result.MezzanineRelPath)
			require.FileExists(t, mezzaninePath)
			requireAudible(t, mezzaninePath)

			// O grupo de áudio do HLS, usado por todas as qualidades, vem
			// direto da mistura de encodeLadder.
			require.FileExists(t, filepath.Join(outputDir, result.AudioRelPath))
		})
	}
}

// Um original sem áudio precisa gerar uma faixa de silêncio, em vez de fazer
// o ffmpeg falhar.
func TestEncoder_Encode_MuteSource_ProducesSilentTrackInsteadOfFailing(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	prober := transcode.NewProber(testFFprobePath())
	probe, err := prober.Probe(context.Background(), "testdata/mute.mp4")
	require.NoError(t, err)
	require.True(t, probe.HasVideo)
	require.EqualValues(t, 0, probe.AudioTracks)

	outputDir := t.TempDir()
	encoder := transcode.NewEncoder(testFFmpegPath())
	result, err := encoder.Encode(context.Background(), transcode.EncodeParams{
		InputPath:             "testdata/mute.mp4",
		OutputDir:             outputDir,
		Variants:              twoTierLadder(),
		SourceDurationSeconds: probe.DurationSeconds,
		SourceWidth:           probe.Width,
		SourceHeight:          probe.Height,
		AudioTracks:           probe.AudioTracks,
	})

	require.NoError(t, err, "a mute source must produce valid HLS, not abort the ffmpeg run")
	require.FileExists(t, filepath.Join(outputDir, result.AudioRelPath), "the shared audio group must still exist, silent")
	require.FileExists(t, filepath.Join(outputDir, result.MezzanineRelPath))
}

var meanVolumeRe = regexp.MustCompile(`mean_volume:\s*(-?[\d.]+)\s*dB`)

// requireAudible mede o volume médio com volumedetect e falha se path
// estiver em silêncio. Acima de -90 dB, há som de verdade, e não só ruído de
// decodificação.
func requireAudible(t *testing.T, path string) {
	t.Helper()
	out, err := exec.Command(testFFmpegPath(), //nolint:gosec
		"-hide_banner", "-nostdin", "-i", path, "-af", "volumedetect", "-f", "null", "-",
	).CombinedOutput()
	require.NoError(t, err, "volumedetect run: %s", out)

	match := meanVolumeRe.FindSubmatch(out)
	require.NotNil(t, match, "volumedetect produced no mean_volume in output: %s", out)
	mean, err := strconv.ParseFloat(string(match[1]), 64)
	require.NoError(t, err)
	require.Greater(t, mean, -90.0, "%s is silent (mean_volume %.1f dB) — a track was dropped", path, mean)
}
