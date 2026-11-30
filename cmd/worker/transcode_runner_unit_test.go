package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

// Confere a tolerância de 2s entre a duração declarada e a medida.
func TestDurationDiverges(t *testing.T) {
	t.Parallel()

	require.False(t, transcode.DurationDiverges(45.5, 45))
	require.False(t, transcode.DurationDiverges(47.9, 46), "within the 2s tolerance")
	require.True(t, transcode.DurationDiverges(50.1, 46), "over the 2s tolerance")
	require.True(t, transcode.DurationDiverges(40, 46), "shorter than declared, still diverges")
}

func TestMillisToSeconds(t *testing.T) {
	t.Parallel()

	require.Nil(t, millisToSeconds(nil))

	ms := int32(1500)
	got := millisToSeconds(&ms)
	require.NotNil(t, got)
	require.InDelta(t, 1.5, *got, 0.0001)
}

func TestContentTypeFor(t *testing.T) {
	t.Parallel()

	require.Equal(t, "application/vnd.apple.mpegurl", contentTypeFor("hls/master.m3u8"))
	require.Equal(t, "video/mp4", contentTypeFor("mezzanine.mp4"))
	require.Equal(t, "video/iso.segment", contentTypeFor("hls/720p30/seg-00001.m4s"))
	require.Equal(t, "image/jpeg", contentTypeFor("poster.jpg"))
	require.Equal(t, "application/octet-stream", contentTypeFor("hls/720p30/init_0.mp4x"))
}

func TestToTranscodeVariants_PreservesLadderOrderAndFields(t *testing.T) {
	t.Parallel()

	specs := media.Ladder(720, 30, media.LadderConfig{Codec: media.CodecH264, Bitrates: media.DefaultLadderBitrates(media.CodecH264)})
	require.NotEmpty(t, specs)

	variants := toTranscodeVariants(specs)

	require.Len(t, variants, len(specs))
	for i, s := range specs {
		require.Equal(t, s.Name, variants[i].Name)
		require.Equal(t, s.Height, variants[i].Height)
		require.Equal(t, s.FPS, variants[i].FPS)
		require.Equal(t, s.MaxRateBPS, variants[i].MaxRateBPS)
	}
}

func TestToRenditionResults_PrefixesPlaylistKeyWithStoragePrefix(t *testing.T) {
	t.Parallel()

	out := toRenditionResults("clips/abc/", []transcode.RenditionOutput{
		{Name: "720p30", Width: 1280, Height: 720, FPS: 30, BandwidthBPS: 3_000_000, PlaylistRelPath: "hls/720p30/index.m3u8", Bytes: 1000},
	})

	require.Len(t, out, 1)
	require.Equal(t, "clips/abc/hls/720p30/index.m3u8", out[0].PlaylistKey)
	require.EqualValues(t, 1000, out[0].Bytes)
}

func TestWaker_BroadcastWakesEveryWaiter(t *testing.T) {
	t.Parallel()

	w := newWaker()
	ctx := context.Background()

	woken := make(chan bool, 3)
	for i := 0; i < 3; i++ {
		go func() {
			woken <- waitForWakeOrDone(ctx, w, time.Minute)
		}()
	}

	time.Sleep(20 * time.Millisecond) // dá tempo para as goroutines chegarem ao select
	w.broadcast()

	for i := 0; i < 3; i++ {
		select {
		case ok := <-woken:
			require.True(t, ok)
		case <-time.After(time.Second):
			t.Fatal("broadcast did not wake every waiter")
		}
	}
}

func TestWaitForWakeOrDone_ReturnsFalseOnContextCancel(t *testing.T) {
	t.Parallel()

	w := newWaker()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	require.False(t, waitForWakeOrDone(ctx, w, time.Minute))
}

func TestSleepOrDone_ReturnsFalseOnContextCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	require.False(t, sleepOrDone(ctx, time.Minute))
}
