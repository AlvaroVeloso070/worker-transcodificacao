package media_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
)

func h264Config() media.LadderConfig {
	return media.LadderConfig{Codec: media.CodecH264, Bitrates: media.DefaultLadderBitrates(media.CodecH264)}
}

func TestLadder_NeverUpscalesHeightOrFPS(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		height, fps  int32
		wantVariants []string
	}{
		{"1080p60 source gets the full ladder", 1080, 60, []string{"1080p60", "720p60", "480p30"}},
		{"720p30 source drops 1080p and caps fps at 30", 720, 30, []string{"720p30", "480p30"}},
		{"480p30 source produces only the bottom rung", 480, 30, []string{"480p30"}},
		{"720p60 source keeps 60fps on the tiers that allow it", 720, 60, []string{"720p60", "480p30"}},
		{"below every tier falls back to one pass-through rendition", 360, 30, []string{"360p30"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := media.Ladder(tt.height, tt.fps, h264Config())

			names := make([]string, len(got))
			for i, spec := range got {
				names[i] = spec.Name
				require.LessOrEqual(t, spec.Height, tt.height, "rendition taller than the source")
				require.LessOrEqual(t, spec.FPS, tt.fps, "rendition higher fps than the source")
				require.Equal(t, spec.FPS*2, spec.GOPFrames, "GOP must be a 2s window")
				require.Equal(t, spec.MaxRateBPS*2, spec.BufsizeBPS)
			}
			require.Equal(t, tt.wantVariants, names)
		})
	}
}

func TestLadder_ZeroHeightProducesNoVariants(t *testing.T) {
	t.Parallel()

	require.Empty(t, media.Ladder(0, 30, h264Config()))
}

func TestLadder_UsesConfiguredBitrates(t *testing.T) {
	t.Parallel()

	cfg := media.LadderConfig{Codec: media.CodecH264, Bitrates: media.LadderBitrates{P1080BPS: 111, P720BPS: 222, P480BPS: 333}}
	got := media.Ladder(1080, 60, cfg)

	require.Len(t, got, 3)
	require.Equal(t, int64(111), got[0].MaxRateBPS, "1080p rung must use the configured bitrate")
	require.Equal(t, int64(222), got[1].MaxRateBPS, "720p rung must use the configured bitrate")
	require.Equal(t, int64(333), got[2].MaxRateBPS, "480p rung must use the configured bitrate")
}

func TestLadder_AV1UsesAV1CRFScale(t *testing.T) {
	t.Parallel()

	h264 := media.Ladder(1080, 60, h264Config())
	av1 := media.Ladder(1080, 60, media.LadderConfig{
		Codec:    media.CodecAV1,
		Bitrates: media.DefaultLadderBitrates(media.CodecAV1),
	})

	require.Equal(t, []int{21, 23, 24}, crfs(h264), "h264 keeps its x264-scale CRF (0-51)")
	require.Equal(t, []int{30, 32, 35}, crfs(av1), "av1 uses its own SVT-AV1-scale CRF (0-63), not the x264 numbers")
}

func crfs(specs []media.RenditionSpec) []int {
	out := make([]int, len(specs))
	for i, s := range specs {
		out[i] = s.CRF
	}
	return out
}
