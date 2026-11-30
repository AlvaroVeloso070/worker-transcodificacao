package transcode

// VideoCodec é o codec de vídeo, o equivalente de media.VideoCodec, que este
// pacote não importa.
type VideoCodec string

// Valores de VideoCodec.
const (
	CodecH264 VideoCodec = "h264"
	CodecAV1  VideoCodec = "av1"
)

// CodecProfile reúne as opções de um codificador do ffmpeg. Trocar só o
// valor de -c:v não basta: o AV1 não tem -profile:v nem -level e desativa a
// detecção de cortes de cena com -svtav1-params, e não com -sc_threshold.
// Por isso buildLadderArgs depende de Codec.
type CodecProfile struct {
	Codec VideoCodec
	// Encoder é o valor de -c:v: "libx264" ou "libsvtav1".
	Encoder string
	// Preset é o valor de -preset, que muda com o codificador: um nome no
	// x264 ("medium") e um número no SVT-AV1 ("4").
	Preset string
	// PixFmt é o valor de -pix_fmt. Vazio deixa o ffmpeg escolher, como no
	// perfil H.264.
	PixFmt string
}

// DefaultProfile é o perfil H.264, usado quando EncodeParams.Profile está
// vazio.
var DefaultProfile = CodecProfile{Codec: CodecH264, Encoder: "libx264", Preset: "medium"}

// AV1Profile é o perfil SVT-AV1. A saída usa 10 bits (yuv420p10le), porque
// os presets de maior qualidade são otimizados para isso. O preset 4 demora
// mais que o 8, mas preserva melhor as cenas de movimento rápido, quase sem
// aumentar o arquivo.
var AV1Profile = CodecProfile{Codec: CodecAV1, Encoder: "libsvtav1", Preset: "4", PixFmt: "yuv420p10le"}

// resolveProfile devolve p ou, se ele estiver vazio, DefaultProfile.
func resolveProfile(p CodecProfile) CodecProfile {
	if p.Codec == "" {
		return DefaultProfile
	}
	return p
}
