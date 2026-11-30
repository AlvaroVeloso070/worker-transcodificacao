package transcode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMezzanineVariant_PicksTallestAtOrBelow720(t *testing.T) {
	t.Parallel()

	fullLadder := []Variant{
		{Name: "1080p60", Height: 1080},
		{Name: "720p60", Height: 720},
		{Name: "480p30", Height: 480},
	}

	tests := []struct {
		name     string
		variants []Variant
		want     string
	}{
		{"full ladder remuxes 720p, not 1080p", fullLadder, "720p60"},
		{"720p source remuxes itself", fullLadder[1:], "720p60"},
		{"480p source remuxes the only rung", fullLadder[2:], "480p30"},
		{"pass-through below every tier", []Variant{{Name: "360p30", Height: 360}}, "360p30"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := mezzanineVariant(tt.variants)
			require.Equal(t, tt.want, got.Name)
			require.LessOrEqual(t, got.Height, mezzanineMaxHeight)
		})
	}
}

// Testa diretamente o mezanino feito do original com 2 ou mais faixas de
// áudio. O teste em encoder_audio_mix_test.go confere só o mezanino
// publicado, que pode ter vindo da variante HLS.
func TestRemuxSourceWithMixedAudio_MixesBothTracks(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	ffmpegPath := envOr("WORKER_TEST_FFMPEG_PATH", "ffmpeg")
	ffprobePath := envOr("WORKER_TEST_FFPROBE_PATH", "ffprobe")

	const fixture = "testdata/two-track-tone-then-silent.mp4"
	prober := NewProber(ffprobePath)
	probe, err := prober.Probe(context.Background(), fixture)
	require.NoError(t, err)
	require.EqualValues(t, 2, probe.AudioTracks)

	encoder := NewEncoder(ffmpegPath)
	out := filepath.Join(t.TempDir(), "mixed.mp4")
	err = encoder.remuxSourceWithMixedAudio(context.Background(), EncodeParams{
		InputPath:             fixture,
		AudioTracks:           probe.AudioTracks,
		SourceDurationSeconds: probe.DurationSeconds,
	}, out)
	require.NoError(t, err)
	require.FileExists(t, out)

	cmd := exec.Command(ffmpegPath, //nolint:gosec
		"-hide_banner", "-nostdin", "-i", out, "-af", "volumedetect", "-f", "null", "-")
	combined, err := cmd.CombinedOutput()
	require.NoError(t, err)

	meanVolumeRe := regexp.MustCompile(`mean_volume:\s*(-?[\d.]+)\s*dB`)
	match := meanVolumeRe.FindSubmatch(combined)
	require.NotNil(t, match, "volumedetect produced no mean_volume in output: %s", combined)
	mean, err := strconv.ParseFloat(string(match[1]), 64)
	require.NoError(t, err)
	require.Greater(t, mean, -90.0, "mezzanine-from-source is silent (mean_volume %.1f dB) — a track was dropped", mean)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
