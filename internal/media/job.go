package media

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

// TranscodeJobStatus corresponde ao enum transcode_job_status.
type TranscodeJobStatus string

// Valores de TranscodeJobStatus.
const (
	TranscodeJobQueued    TranscodeJobStatus = "queued"
	TranscodeJobRunning   TranscodeJobStatus = "running"
	TranscodeJobSucceeded TranscodeJobStatus = "succeeded"
	TranscodeJobFailed    TranscodeJobStatus = "failed"
)

// maxTranscodeAttempts é o número de tentativas, já contando a atual, a
// partir do qual uma falha é definitiva.
const maxTranscodeAttempts = 3

// TranscodeJob é um job reivindicado. Traz de media_assets tudo de que
// processJob precisa (SourceKey, StoragePrefix e DeclaredDurationSeconds),
// para evitar outra consulta.
type TranscodeJob struct {
	ID                      uuid.UUID
	ClipID                  uuid.UUID
	Status                  TranscodeJobStatus
	TrimStartMs             *int32
	TrimEndMs               *int32
	Attempts                int16
	SourceKey               string
	StoragePrefix           string
	DeclaredDurationSeconds int32
}

// RenditionSpec é uma qualidade HLS planejada, com o CRF, o maxrate e o GOP
// usados pelo ffmpeg. As dimensões reais vêm depois, em RenditionResult.
type RenditionSpec struct {
	Name       string
	Height     int32
	FPS        int32
	CRF        int
	MaxRateBPS int64
	BufsizeBPS int64
	GOPFrames  int32
}

// ladderTier é um dos três degraus fixos do ladder. Só são gerados os que
// não passam da altura do original: nunca há aumento de resolução.
type ladderTier struct {
	height     int32
	fpsCap     int32
	crf        int
	maxRateBPS int64
}

// LadderBitrates é o -maxrate de cada resolução, em bits por segundo
// (WORKER_LADDER_1080P_BPS, _720P_BPS e _480P_BPS). Os testes usam valores
// bem menores, para codificar rápido.
type LadderBitrates struct {
	P1080BPS int64
	P720BPS  int64
	P480BPS  int64
}

// VideoCodec é o codec usado na transcodificação
// (WORKER_TRANSCODE_VIDEO_CODEC). É um tipo próprio, e não uma string,
// porque dele dependem a escala do CRF, os bitrates padrão e o perfil do
// ffmpeg. config.Load valida o valor na inicialização.
type VideoCodec string

// Valores de VideoCodec.
const (
	CodecH264 VideoCodec = "h264"
	CodecAV1  VideoCodec = "av1"
)

// LadderConfig reúne o que Ladder precisa: o codec define a escala do CRF (0
// a 51 no x264, 0 a 63 no SVT-AV1), e Bitrates, o -maxrate de cada
// resolução.
type LadderConfig struct {
	Codec    VideoCodec
	Bitrates LadderBitrates
}

// DefaultLadderBitrates devolve os bitrates padrão de cada codec, os mesmos
// de config.Load. Os do AV1 são menores: esse é o ganho em troca da menor
// compatibilidade.
func DefaultLadderBitrates(codec VideoCodec) LadderBitrates {
	if codec == CodecAV1 {
		return LadderBitrates{P1080BPS: 4_000_000, P720BPS: 2_000_000, P480BPS: 1_000_000}
	}
	return LadderBitrates{P1080BPS: 6_000_000, P720BPS: 3_000_000, P480BPS: 1_500_000}
}

// ladderCRF devolve o CRF de cada degrau, conforme o codec. As escalas do
// x264 (0 a 51) e do SVT-AV1 (0 a 63) são diferentes, então um valor não
// pode ser calculado a partir do outro. Para uma qualidade parecida, o do
// AV1 é maior.
func ladderCRF(codec VideoCodec) (p1080, p720, p480 int) {
	if codec == CodecAV1 {
		return 30, 32, 35
	}
	return 21, 23, 24
}

func ladderTiers(cfg LadderConfig) []ladderTier {
	crf1080, crf720, crf480 := ladderCRF(cfg.Codec)
	return []ladderTier{
		{height: 1080, fpsCap: 60, crf: crf1080, maxRateBPS: cfg.Bitrates.P1080BPS},
		{height: 720, fpsCap: 60, crf: crf720, maxRateBPS: cfg.Bitrates.P720BPS},
		{height: 480, fpsCap: 30, crf: crf480, maxRateBPS: cfg.Bitrates.P480BPS},
	}
}

// Ladder devolve as qualidades HLS a gerar para um original com essa altura
// e esse fps. Nenhuma passa da altura nem do fps do original, e o nome
// reflete o que foi de fato codificado: um original 720p30 gera "720p30" e
// "480p30", nunca "720p60". Se o original for menor que todos os degraus, é
// gerada uma única qualidade, na altura dele.
func Ladder(sourceHeight, sourceFPS int32, cfg LadderConfig) []RenditionSpec {
	tiers := ladderTiers(cfg)
	var specs []RenditionSpec
	for _, tier := range tiers {
		if tier.height > sourceHeight {
			continue
		}
		specs = append(specs, renditionSpecFromTier(tier, tier.height, sourceFPS))
	}
	if len(specs) == 0 && sourceHeight > 0 {
		smallest := tiers[len(tiers)-1]
		specs = append(specs, renditionSpecFromTier(smallest, sourceHeight, sourceFPS))
	}
	return specs
}

func renditionSpecFromTier(tier ladderTier, height, sourceFPS int32) RenditionSpec {
	fps := tier.fpsCap
	if sourceFPS > 0 && sourceFPS < fps {
		fps = sourceFPS
	}
	return RenditionSpec{
		Name:       fmt.Sprintf("%dp%d", height, fps),
		Height:     height,
		FPS:        fps,
		CRF:        tier.crf,
		MaxRateBPS: tier.maxRateBPS,
		BufsizeBPS: tier.maxRateBPS * 2,
		GOPFrames:  fps * 2, // GOP de 2s, que divide exatamente os 4s de hls_time.
	}
}

// RenditionResult é uma qualidade HLS já codificada e publicada: as
// dimensões reais, a chave da playlist e o total de bytes (segmentos,
// arquivo de inicialização e playlist).
type RenditionResult struct {
	Name         string
	Width        int32
	Height       int32
	FPS          int32
	BandwidthBPS int32
	PlaylistKey  string
	Bytes        int64
}

// TranscodeResult é o que CompleteTranscodeJob grava ao fim do processo.
type TranscodeResult struct {
	DurationSeconds     int32
	Width               int32
	Height              int32
	FPS                 int32
	MezzanineKey        string
	MezzanineBytes      int64
	MezzanineFromSource bool
	PosterKey           string
	HLSMasterKey        string
	TotalBytes          int64
	Renditions          []RenditionResult
	VideoCodec          VideoCodec
	// AudioTrackCount é o número de faixas de áudio do original e serve para
	// diagnóstico. 0 significa que não havia áudio.
	AudioTrackCount int32
}

// nextRunAfter calcula quando um job que falhou pode ser executado de novo:
// agora + 2^attempts * 30s, com attempts já incrementado. A primeira espera
// é de 60s, e a segunda, de 120s. É uma função separada para poder ser
// testada sem banco.
func nextRunAfter(attempts int16) time.Time {
	backoff := time.Duration(1<<uint(attempts)) * 30 * time.Second
	return time.Now().Add(backoff)
}
