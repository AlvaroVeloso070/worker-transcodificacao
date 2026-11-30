package transcode_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

// av1Ladder tem um único degrau, na resolução do arquivo de teste, porque
// codificar em AV1 é lento.
func av1Ladder() []transcode.Variant {
	return []transcode.Variant{
		{Name: "480p30", Height: 480, FPS: 30, CRF: 35, MaxRateBPS: 500_000, BufsizeBPS: 1_000_000, GOPFrames: 60},
	}
}

func TestEncoder_Encode_AV1Profile_ProducesAV1Output(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	requireEncoder(t, "libsvtav1")

	prober := transcode.NewProber(testFFprobePath())
	probe, err := prober.Probe(context.Background(), fixtureMP4)
	require.NoError(t, err)

	outputDir := t.TempDir()
	encoder := transcode.NewEncoder(testFFmpegPath())

	result, err := encoder.Encode(context.Background(), transcode.EncodeParams{
		InputPath:             fixtureMP4,
		OutputDir:             outputDir,
		Variants:              av1Ladder(),
		SourceDurationSeconds: probe.DurationSeconds,
		SourceWidth:           probe.Width,
		SourceHeight:          probe.Height,
		Profile:               transcode.AV1Profile,
	})
	require.NoError(t, err)

	// O mezanino é uma cópia da variante codificada, então o codec dele
	// mostra que o perfil AV1 foi mesmo usado.
	codec := ffprobeVideoCodec(t, outputDir+"/"+result.MezzanineRelPath)
	require.Equal(t, "av1", codec, "mezzanine must carry the AV1 stream the ladder encoded")
}

// Confere na prática que -maxrate e -bufsize limitam a saída do libsvtav1. O
// AV1Profile não define mbr=; se este teste falhar, será preciso defini-lo.
func TestEncoder_Encode_AV1RespectsMaxrate(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}
	requireEncoder(t, "libsvtav1")

	prober := transcode.NewProber(testFFprobePath())
	probe, err := prober.Probe(context.Background(), fixtureMP4)
	require.NoError(t, err)

	outputDir := t.TempDir()
	encoder := transcode.NewEncoder(testFFmpegPath())

	variants := av1Ladder()
	result, err := encoder.Encode(context.Background(), transcode.EncodeParams{
		InputPath:             fixtureMP4,
		OutputDir:             outputDir,
		Variants:              variants,
		SourceDurationSeconds: probe.DurationSeconds,
		SourceWidth:           probe.Width,
		SourceHeight:          probe.Height,
		Profile:               transcode.AV1Profile,
	})
	require.NoError(t, err)

	bytes := result.Renditions[0].Bytes
	actualBPS := float64(bytes*8) / probe.DurationSeconds
	// A margem é grande porque o codificador pode passar do limite por pouco
	// tempo, e o vídeo só tem 5s.
	require.Less(t, actualBPS, float64(variants[0].MaxRateBPS)*2.0,
		"AV1 output bitrate must stay in the ballpark of -maxrate, not run away uncapped")
}

func ffprobeVideoCodec(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command(testFFprobePath(),
		"-v", "quiet", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name", "-of", "json", path,
	).Output()
	require.NoError(t, err)

	var parsed struct {
		Streams []struct {
			CodecName string `json:"codec_name"`
		} `json:"streams"`
	}
	require.NoError(t, json.Unmarshal(out, &parsed))
	require.Len(t, parsed.Streams, 1)
	return parsed.Streams[0].CodecName
}
