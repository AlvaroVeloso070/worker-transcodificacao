package transcode_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

// twoTierLadder equivale ao resultado de media.Ladder para um vídeo 720p30.
// Fica aqui porque este pacote não importa media.
func twoTierLadder() []transcode.Variant {
	return []transcode.Variant{
		{Name: "720p30", Height: 720, FPS: 30, CRF: 23, MaxRateBPS: 3_000_000, BufsizeBPS: 6_000_000, GOPFrames: 60},
		{Name: "480p30", Height: 480, FPS: 30, CRF: 24, MaxRateBPS: 1_500_000, BufsizeBPS: 3_000_000, GOPFrames: 60},
	}
}

func TestEncoder_Encode_ProducesLadderMezzanineAndPoster(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	prober := transcode.NewProber(testFFprobePath())
	probe, err := prober.Probe(context.Background(), fixtureMP4)
	require.NoError(t, err)

	outputDir := t.TempDir()
	encoder := transcode.NewEncoder(testFFmpegPath())

	var progressCalls []int
	result, err := encoder.Encode(context.Background(), transcode.EncodeParams{
		InputPath:             fixtureMP4,
		OutputDir:             outputDir,
		Variants:              twoTierLadder(),
		SourceDurationSeconds: probe.DurationSeconds,
		SourceWidth:           probe.Width,
		SourceHeight:          probe.Height,
		AudioTracks:           probe.AudioTracks,
		OnProgress:            func(pct int) { progressCalls = append(progressCalls, pct) },
	})

	require.NoError(t, err)

	require.Len(t, result.Renditions, 2)
	require.Equal(t, "720p30", result.Renditions[0].Name)
	require.EqualValues(t, 1280, result.Renditions[0].Width, "720p tier at the source's own height keeps the source's width")
	require.EqualValues(t, 720, result.Renditions[0].Height)
	require.Positive(t, result.Renditions[0].Bytes)
	require.Equal(t, "480p30", result.Renditions[1].Name)
	require.EqualValues(t, 854, result.Renditions[1].Width, "1280x720 scaled to h=480 rounds to the nearest even width")
	require.EqualValues(t, 480, result.Renditions[1].Height)
	require.Positive(t, result.Renditions[1].Bytes)

	for _, r := range result.Renditions {
		require.FileExists(t, filepath.Join(outputDir, r.PlaylistRelPath))
	}
	require.FileExists(t, filepath.Join(outputDir, result.MasterRelPath))
	master, err := os.ReadFile(filepath.Join(outputDir, result.MasterRelPath))
	require.NoError(t, err)
	require.Contains(t, string(master), "720p30/index.m3u8")
	require.Contains(t, string(master), "480p30/index.m3u8")

	// O grupo de áudio compartilhado (hls/audio/) não aparece em
	// result.Renditions, mas todas as qualidades dependem dele.
	require.Equal(t, "hls/audio/index.m3u8", result.AudioRelPath)
	require.FileExists(t, filepath.Join(outputDir, result.AudioRelPath))
	require.Contains(t, string(master), "audio/index.m3u8")

	require.Equal(t, "mezzanine.mp4", result.MezzanineRelPath)
	require.FileExists(t, filepath.Join(outputDir, result.MezzanineRelPath))
	require.Positive(t, result.MezzanineBytes)

	require.Equal(t, "poster.jpg", result.PosterRelPath)
	require.FileExists(t, filepath.Join(outputDir, result.PosterRelPath))

	require.NotEmpty(t, progressCalls, "OnProgress must be called at least once during the ladder encode")
	require.LessOrEqual(t, progressCalls[len(progressCalls)-1], 100)
}

func TestEncoder_Encode_NeverUploadsCandidateFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	prober := transcode.NewProber(testFFprobePath())
	probe, err := prober.Probe(context.Background(), fixtureMP4)
	require.NoError(t, err)

	outputDir := t.TempDir()
	encoder := transcode.NewEncoder(testFFmpegPath())

	_, err = encoder.Encode(context.Background(), transcode.EncodeParams{
		InputPath:             fixtureMP4,
		OutputDir:             outputDir,
		Variants:              twoTierLadder(),
		SourceDurationSeconds: probe.DurationSeconds,
		SourceWidth:           probe.Width,
		SourceHeight:          probe.Height,
		AudioTracks:           probe.AudioTracks,
	})
	require.NoError(t, err)

	// As duas versões candidatas do mezanino não podem sobrar: só a
	// escolhida, com o nome mezzanine.mp4.
	require.NoFileExists(t, filepath.Join(outputDir, "mezzanine-from-variant.mp4"))
	require.NoFileExists(t, filepath.Join(outputDir, "mezzanine-from-source.mp4"))
}

func TestEncoder_Encode_NoVariants_ReturnsError(t *testing.T) {
	encoder := transcode.NewEncoder(testFFmpegPath())

	_, err := encoder.Encode(context.Background(), transcode.EncodeParams{
		InputPath: fixtureMP4,
		OutputDir: t.TempDir(),
	})

	require.Error(t, err)
}
