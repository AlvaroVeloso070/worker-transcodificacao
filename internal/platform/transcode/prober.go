// Package transcode executa o ffmpeg e o ffprobe para converter um vídeo em
// HLS com segmentos fmp4. Não conhece o banco nem o storage: recebe e gera
// arquivos locais, então pode ser testado isoladamente.
package transcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Prober executa o ffprobe.
type Prober struct {
	ffprobePath string
}

// NewProber cria um Prober. Com ffprobePath vazio, procura "ffprobe" no
// PATH.
func NewProber(ffprobePath string) *Prober {
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	return &Prober{ffprobePath: ffprobePath}
}

// Probe é o resultado da análise do original: se há vídeo, a duração
// (comparada com a declarada, com tolerância de 2s) e as dimensões e o fps
// usados em media.Ladder. AudioTracks é o número de faixas de áudio; 0 é
// válido, e o encoder decide o que fazer.
type Probe struct {
	HasVideo        bool
	DurationSeconds float64
	Width           int32
	Height          int32
	FPS             int32
	AudioTracks     int32
	// Container é o format_name do ffprobe (por exemplo,
	// "mov,mp4,m4a,3gp,3g2,mj2"), usado em CheckSourceContainer.
	Container string
}

type ffprobeStream struct {
	CodecType    string `json:"codec_type"`
	CodecName    string `json:"codec_name"`
	Width        int32  `json:"width"`
	Height       int32  `json:"height"`
	RFrameRate   string `json:"r_frame_rate"`
	AvgFrameRate string `json:"avg_frame_rate"`
	Duration     string `json:"duration"`
}

type ffprobeFormat struct {
	Duration   string `json:"duration"`
	FormatName string `json:"format_name"`
}

// ErrUnsupportedContainer indica que o original não é MP4/QuickTime nem
// Matroska/WebM. Conferir só a extensão não basta: uma entrada HLS ou
// concat faria o ffmpeg incluir no clipe outros arquivos do disco do
// worker. Por isso o conteúdo também é conferido, antes de qualquer comando
// do ffmpeg.
var ErrUnsupportedContainer = errors.New("transcode: unsupported container")

// sourceContainers são os valores de format_name aceitos: mp4/mov e mkv.
var sourceContainers = map[string]bool{
	"mov,mp4,m4a,3gp,3g2,mj2": true,
	"matroska,webm":           true,
}

// CheckSourceContainer confere o container do original logo depois de
// Probe. Probe não faz essa verificação porque os testes do encoder também
// o usam para analisar saídas HLS e JPEG.
func CheckSourceContainer(p Probe) error {
	if !sourceContainers[p.Container] {
		return fmt.Errorf("%w: %q", ErrUnsupportedContainer, p.Container)
	}
	return nil
}

type ffprobeOutput struct {
	Streams []ffprobeStream `json:"streams"`
	Format  ffprobeFormat   `json:"format"`
}

// Probe executa o ffprobe em path e interpreta o resultado. Um arquivo sem
// vídeo devolve HasVideo=false, sem erro; é o worker que o trata como
// falha.
func (p *Prober) Probe(ctx context.Context, path string) (Probe, error) {
	cmd := exec.CommandContext(ctx, p.ffprobePath,
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return Probe{}, fmt.Errorf("ffprobe %s: %w", path, exitErr(err))
	}

	var raw ffprobeOutput
	if err := json.Unmarshal(out, &raw); err != nil {
		return Probe{}, fmt.Errorf("parse ffprobe output for %s: %w", path, err)
	}

	var video *ffprobeStream
	var audioTracks int32
	for i, s := range raw.Streams {
		switch s.CodecType {
		case "video":
			if video == nil {
				video = &raw.Streams[i]
			}
		case "audio":
			audioTracks++
		}
	}
	if video == nil {
		return Probe{AudioTracks: audioTracks, Container: raw.Format.FormatName}, nil
	}

	duration, err := strconv.ParseFloat(strings.TrimSpace(raw.Format.Duration), 64)
	if err != nil || duration <= 0 {
		// Alguns containers só informam a duração no stream.
		duration, _ = strconv.ParseFloat(strings.TrimSpace(video.Duration), 64)
	}

	fps := parseFrameRate(video.AvgFrameRate)
	if fps <= 0 {
		fps = parseFrameRate(video.RFrameRate)
	}

	return Probe{
		HasVideo:        true,
		DurationSeconds: duration,
		Width:           video.Width,
		Height:          video.Height,
		FPS:             fps,
		AudioTracks:     audioTracks,
		Container:       raw.Format.FormatName,
	}, nil
}

// durationToleranceSeconds é a diferença máxima, em segundos, entre a
// duração declarada e a medida.
const durationToleranceSeconds = 2.0

// DurationDiverges compara a duração declarada com a medida pelo ffprobe. A
// declarada não é confiável, porque foi informada antes da análise do
// arquivo.
func DurationDiverges(probedSeconds float64, declaredSeconds int32) bool {
	return secondsDiverge(probedSeconds, float64(declaredSeconds))
}

func secondsDiverge(a, b float64) bool {
	diff := a - b
	if diff < 0 {
		diff = -diff
	}
	return diff > durationToleranceSeconds
}

// parseFrameRate converte uma fração do ffprobe ("30000/1001", "30/1") em
// um fps inteiro, arredondado.
func parseFrameRate(rate string) int32 {
	parts := strings.SplitN(rate, "/", 2)
	if len(parts) != 2 {
		return 0
	}
	num, err1 := strconv.ParseFloat(parts[0], 64)
	den, err2 := strconv.ParseFloat(parts[1], 64)
	if err1 != nil || err2 != nil || den == 0 {
		return 0
	}
	return int32(num/den + 0.5)
}

// exitErr inclui no *exec.ExitError a saída de erro do processo, que traz o
// diagnóstico do ffmpeg ou do ffprobe.
func exitErr(err error) error {
	if exit, ok := err.(*exec.ExitError); ok && len(exit.Stderr) > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
	}
	return err
}
