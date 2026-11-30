package transcode

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// argsFixture é um ladder de dois degraus, suficiente para todos os casos de
// buildLadderArgs.
func argsFixture() []Variant {
	return []Variant{
		{Name: "720p30", Height: 720, FPS: 30, CRF: 23, MaxRateBPS: 3_000_000, BufsizeBPS: 6_000_000, GOPFrames: 60},
		{Name: "480p30", Height: 480, FPS: 30, CRF: 24, MaxRateBPS: 1_500_000, BufsizeBPS: 3_000_000, GOPFrames: 60},
	}
}

// Confere, argumento por argumento, o comando gerado com o perfil H.264.
func TestBuildLadderArgs_H264MatchesPreE27Args(t *testing.T) {
	t.Parallel()

	variants := argsFixture()
	want := []string{
		"-hide_banner", "-nostdin", "-y",
		"-i", "in.mp4",
		"-filter_complex", buildFilterComplex(variants),
		"-map", "[v1o]", "-c:v:0", "libx264", "-crf:v:0", "23", "-maxrate:v:0", "3000000", "-bufsize:v:0", "6000000", "-g:v:0", "60",
		"-map", "[v2o]", "-c:v:1", "libx264", "-crf:v:1", "24", "-maxrate:v:1", "1500000", "-bufsize:v:1", "3000000", "-g:v:1", "60",
		"-map", "a:0", "-c:a", "aac", "-b:a", "128k", "-ac", "2",
		"-preset", "medium", "-profile:v", "high", "-level", "4.2",
		"-keyint_min", "60", "-sc_threshold", "0",
		"-f", "hls", "-hls_time", "4", "-hls_playlist_type", "vod",
		"-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join("%v", "seg-%05d.m4s"),
		"-master_pl_name", "master.m3u8",
		"-var_stream_map", buildVarStreamMap(variants),
		"-progress", "pipe:1", "-nostats",
		filepath.Join("%v", "index.m3u8"),
	}

	// Quem chama sempre define AudioTracks a partir da análise do arquivo. O
	// valor zero significa "sem áudio".
	gotZeroValue := buildLadderArgs(EncodeParams{InputPath: "in.mp4", Variants: variants, AudioTracks: 1})
	require.Equal(t, want, gotZeroValue, "EncodeParams{} (zero-value Profile) must keep producing today's H.264 command")

	gotExplicit := buildLadderArgs(EncodeParams{InputPath: "in.mp4", Variants: variants, Profile: DefaultProfile, AudioTracks: 1})
	require.Equal(t, want, gotExplicit, "DefaultProfile must produce the same command as the zero value")
}

func TestBuildLadderArgs_AV1OmitsH264OnlyFlagsAndSetsItsOwn(t *testing.T) {
	t.Parallel()

	variants := argsFixture()
	args := buildLadderArgs(EncodeParams{InputPath: "in.mp4", Variants: variants, Profile: AV1Profile, AudioTracks: 1})

	require.Contains(t, args, "libsvtav1", "encoder must switch to libsvtav1")
	require.NotContains(t, args, "libx264")

	for _, h264Only := range []string{"-profile:v", "-level", "-keyint_min", "-sc_threshold"} {
		require.NotContains(t, args, h264Only, "AV1 profile must not emit H.264-only flags")
	}

	requireFlagValue(t, args, "-pix_fmt", "yuv420p10le")
	requireFlagValue(t, args, "-svtav1-params", "tune=0:scd=0")
	requireFlagValue(t, args, "-preset", "4")
}

// requireFlagValue confere se value vem logo depois de flag. Isso é mais
// rigoroso que verificar se os dois aparecem em args.
func requireFlagValue(t *testing.T, args []string, flag, value string) {
	t.Helper()
	for i, a := range args {
		if a == flag && i+1 < len(args) && args[i+1] == value {
			return
		}
	}
	t.Errorf("expected %q immediately followed by %q in %v", flag, value, args)
}

// Sem faixas de áudio, `-map a:0` não encontraria nada e o ffmpeg falharia.
// Por isso, é gerada uma faixa de silêncio com duração limitada.
func TestBuildLadderArgs_ZeroAudioTracksSynthesizesSilence(t *testing.T) {
	t.Parallel()

	variants := argsFixture()
	args := buildLadderArgs(EncodeParams{
		InputPath: "in.mp4", Variants: variants, AudioTracks: 0, SourceDurationSeconds: 47,
	})

	require.NotContains(t, args, "a:0", "no real audio stream exists to map")
	requireFlagValue(t, args, "-f", "lavfi")
	require.Contains(t, args, "anullsrc=channel_layout=stereo:sample_rate=48000")

	idx := indexOf(t, args, "-filter_complex")
	require.Contains(t, args[idx+1], "[1:a]atrim=duration=47.000,asetpts=PTS-STARTPTS[aout]",
		"synthetic silence must be trimmed to the encode's own duration, not left unbounded")

	requireFlagValue(t, args, "-map", "[aout]")
	requireFlagValue(t, args, "-c:a", "aac")
}

// Com duas faixas, cada uma passa por aformat, e o amix soma todas sem
// reduzir o volume (normalize=0), seguido de um limitador.
func TestBuildLadderArgs_TwoAudioTracksMixesWithoutAttenuation(t *testing.T) {
	t.Parallel()

	variants := argsFixture()
	args := buildLadderArgs(EncodeParams{InputPath: "in.mp4", Variants: variants, AudioTracks: 2})

	idx := indexOf(t, args, "-filter_complex")
	graph := args[idx+1]
	require.Contains(t, graph, "[0:a:0]aformat=sample_fmts=fltp:sample_rates=48000:channel_layouts=stereo[a0]")
	require.Contains(t, graph, "[0:a:1]aformat=sample_fmts=fltp:sample_rates=48000:channel_layouts=stereo[a1]")
	require.Contains(t, graph, "[a0][a1]amix=inputs=2:duration=longest:dropout_transition=0:normalize=0,alimiter=limit=0.891[aout]")

	requireFlagValue(t, args, "-map", "[aout]")
	requireNoFlagValue(t, args, "-f", "lavfi", "no extra ffmpeg input is needed — every track lives in the main input")
}

// requireNoFlagValue é o contrário de requireFlagValue. Não basta conferir
// se flag aparece, porque -f, por exemplo, também é usada em "-f hls".
func requireNoFlagValue(t *testing.T, args []string, flag, value, msg string) {
	t.Helper()
	for i, a := range args {
		if a == flag && i+1 < len(args) && args[i+1] == value {
			t.Errorf("%s: did not expect %q immediately followed by %q in %v", msg, flag, value, args)
			return
		}
	}
}

func indexOf(t *testing.T, args []string, want string) int {
	t.Helper()
	for i, a := range args {
		if a == want {
			return i
		}
	}
	t.Fatalf("expected %q somewhere in %v", want, args)
	return -1
}

// Mesmo com uma única qualidade, o HLS precisa do grupo de áudio.
func TestBuildHLSArgs_OneRung(t *testing.T) {
	t.Parallel()

	variants := []Variant{
		{Name: "720p30", Height: 720, FPS: 30},
	}
	got := buildHLSArgs(variants)
	want := []string{
		"-f", "hls", "-hls_time", "4", "-hls_playlist_type", "vod",
		"-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join("%v", "seg-%05d.m4s"),
		"-master_pl_name", "master.m3u8",
		"-var_stream_map", "v:0,agroup:aud,name:720p30 a:0,agroup:aud,name:audio,default:yes",
		"-progress", "pipe:1", "-nostats",
		filepath.Join("%v", "index.m3u8"),
	}
	require.Equal(t, want, got)
}

// Confere -var_stream_map com as três qualidades e os argumentos que não
// mudam com o número delas: tipo e nomes dos segmentos e o nome da playlist
// principal.
func TestBuildHLSArgs_ThreeRungs(t *testing.T) {
	t.Parallel()

	variants := []Variant{
		{Name: "1080p60", Height: 1080, FPS: 60},
		{Name: "720p60", Height: 720, FPS: 60},
		{Name: "480p30", Height: 480, FPS: 30},
	}
	got := buildHLSArgs(variants)
	want := []string{
		"-f", "hls", "-hls_time", "4", "-hls_playlist_type", "vod",
		"-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join("%v", "seg-%05d.m4s"),
		"-master_pl_name", "master.m3u8",
		"-var_stream_map", "v:0,agroup:aud,name:1080p60 v:1,agroup:aud,name:720p60 v:2,agroup:aud,name:480p30 a:0,agroup:aud,name:audio,default:yes",
		"-progress", "pipe:1", "-nostats",
		filepath.Join("%v", "index.m3u8"),
	}
	require.Equal(t, want, got)

	// Faz a mesma verificação com a função real, em vez de uma cópia do
	// texto.
	idx := indexOf(t, got, "-var_stream_map")
	require.Equal(t, buildVarStreamMap(variants), got[idx+1], "-var_stream_map value must come straight from buildVarStreamMap")
}

func TestBuildLadderArgs_AV1WithoutPixFmtOmitsFlag(t *testing.T) {
	t.Parallel()

	profile := CodecProfile{Codec: CodecAV1, Encoder: "libsvtav1", Preset: "8"}
	args := buildLadderArgs(EncodeParams{InputPath: "in.mp4", Variants: argsFixture(), Profile: profile})

	require.NotContains(t, args, "-pix_fmt", "an empty PixFmt must omit the flag rather than emit -pix_fmt \"\"")
}
