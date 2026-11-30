package transcode

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// HLSTimeSeconds é a duração desejada de cada segmento HLS (-hls_time).
const HLSTimeSeconds = 4

// Variant é uma qualidade HLS planejada, o equivalente de
// media.RenditionSpec. Este pacote não importa o domínio, então quem chama
// faz a conversão. As variantes vêm da maior para a menor, para que
// mezzanineVariant encontre a primeira de até 720p.
type Variant struct {
	Name       string
	Height     int32
	FPS        int32
	CRF        int
	MaxRateBPS int64
	BufsizeBPS int64
	GOPFrames  int32
}

// EncodeParams é a entrada de Encode.
type EncodeParams struct {
	// InputPath é o arquivo original, no disco local.
	InputPath string
	// OutputDir recebe todos os arquivos gerados (hls/, mezzanine.mp4 e
	// poster.jpg). Precisa existir ou poder ser criado.
	OutputDir string
	// Variants são as qualidades a gerar, da maior para a menor. Veja
	// media.Ladder.
	Variants []Variant
	// SourceDurationSeconds é a duração medida do original. Converte em
	// porcentagem o out_time_ms informado pelo ffmpeg.
	SourceDurationSeconds float64
	// SourceWidth e SourceHeight são as dimensões medidas do original. Com
	// elas, widthForHeight calcula a largura real de cada qualidade, como o
	// filtro `scale=-2:H` do ffmpeg.
	SourceWidth, SourceHeight int32
	// TrimStartSeconds e TrimEndSeconds são um pequeno ajuste de corte no
	// início e no fim. Normalmente são nulos.
	TrimStartSeconds *float64
	TrimEndSeconds   *float64
	// Profile escolhe o codificador do ffmpeg. Vazio equivale a
	// DefaultProfile (H.264).
	Profile CodecProfile
	// AudioTracks é o número de faixas de áudio do original. Com 1, a faixa é
	// usada diretamente; com 0, é gerada uma faixa estéreo em silêncio; com 2
	// ou mais, buildAudioFilter mistura todas.
	AudioTracks int32
	// OnProgress recebe o progresso da codificação, de 0 a 100. Pode ser
	// nulo. Quem chama limita a frequência das gravações.
	OnProgress func(percent int)
	// UserPosterPath é a capa escolhida pelo usuário, já no disco local: este
	// pacote não acessa o storage, então o worker faz o download. Vazio
	// significa que a capa será extraída do vídeo.
	UserPosterPath string
}

// RenditionOutput é uma qualidade HLS já codificada e medida.
type RenditionOutput struct {
	Name         string
	Width        int32
	Height       int32
	FPS          int32
	BandwidthBPS int32
	// PlaylistRelPath é relativo a EncodeParams.OutputDir (por exemplo,
	// "hls/720p30/index.m3u8"). Quem chama o converte em chave do storage.
	PlaylistRelPath string
	// Bytes soma a playlist, o arquivo de inicialização e os segmentos.
	Bytes int64
}

// Result descreve tudo o que Encode gerou, com caminhos relativos a
// EncodeParams.OutputDir.
type Result struct {
	Renditions []RenditionOutput
	// AudioRelPath é a playlist do grupo de áudio compartilhado (hls/audio/).
	// Não aparece em Renditions porque não é uma qualidade de vídeo, mas
	// precisa ser publicada do mesmo jeito: todas as qualidades dependem
	// dela.
	AudioRelPath        string
	MasterRelPath       string
	MezzanineRelPath    string
	MezzanineBytes      int64
	MezzanineFromSource bool
	PosterRelPath       string
	// PosterFromUser é true quando a capa veio de
	// EncodeParams.UserPosterPath, e não do vídeo. É só informativo: a
	// publicação é igual nos dois casos.
	PosterFromUser bool
}

// Encoder executa o ffmpeg.
type Encoder struct {
	ffmpegPath string
}

// NewEncoder cria um Encoder. Com ffmpegPath vazio, procura "ffmpeg" no
// PATH.
func NewEncoder(ffmpegPath string) *Encoder {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	return &Encoder{ffmpegPath: ffmpegPath}
}

// Encode faz todo o processamento de um clipe: o ladder HLS, numa única
// execução do ffmpeg, depois o mezanino e a capa. Limpar o destino antes de
// publicar é responsabilidade de quem chama.
func (e *Encoder) Encode(ctx context.Context, p EncodeParams) (Result, error) {
	if len(p.Variants) == 0 {
		return Result{}, fmt.Errorf("transcode: no variants to encode")
	}
	// encodeLadder roda dentro do diretório de saída do HLS, para o ffmpeg
	// resolver corretamente os caminhos com %v. Um InputPath relativo deixaria
	// de funcionar, por isso os caminhos viram absolutos.
	var err error
	if p.InputPath, err = filepath.Abs(p.InputPath); err != nil {
		return Result{}, fmt.Errorf("resolve input path: %w", err)
	}
	if p.OutputDir, err = filepath.Abs(p.OutputDir); err != nil {
		return Result{}, fmt.Errorf("resolve output dir: %w", err)
	}

	hlsDir := filepath.Join(p.OutputDir, "hls")
	if err := os.MkdirAll(hlsDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("create hls output dir: %w", err)
	}

	if err := e.encodeLadder(ctx, p, hlsDir); err != nil {
		return Result{}, err
	}

	renditions, err := measureRenditions(hlsDir, p.Variants, p.SourceWidth, p.SourceHeight)
	if err != nil {
		return Result{}, err
	}

	mezzanineRelPath, mezzanineBytes, fromSource, err := e.buildMezzanine(ctx, p, hlsDir)
	if err != nil {
		return Result{}, err
	}

	posterRelPath, posterFromUser, err := e.poster(ctx, p)
	if err != nil {
		return Result{}, err
	}

	return Result{
		Renditions:          renditions,
		AudioRelPath:        filepath.ToSlash(filepath.Join("hls", audioName, "index.m3u8")),
		MasterRelPath:       "hls/master.m3u8",
		MezzanineRelPath:    mezzanineRelPath,
		MezzanineBytes:      mezzanineBytes,
		MezzanineFromSource: fromSource,
		PosterRelPath:       posterRelPath,
		PosterFromUser:      posterFromUser,
	}, nil
}

// audioName é o nome do grupo de áudio compartilhado ("name:" em
// buildVarStreamMap). O ffmpeg também o usa no lugar de %v, então ele é o
// nome do diretório do áudio: hls/audio/.
const audioName = "audio"

// mezzanineMaxHeight é a altura máxima da qualidade HLS usada no mezanino.
const mezzanineMaxHeight int32 = 720

// mezzanineSourceWinSlack é quanto menor o mezanino feito do original
// precisa ser para substituir o feito da variante HLS. Diferenças abaixo de
// 1 KiB vêm só do empacotamento do ffmpeg.
const mezzanineSourceWinSlack int64 = 1024

// mezzanineVariant devolve a qualidade usada em mezzanine.mp4: a maior que
// não passa de mezzanineMaxHeight. variants vem da maior para a menor e não
// pode ser vazia; Encode já recusa um ladder vazio.
func mezzanineVariant(variants []Variant) Variant {
	for _, v := range variants {
		if v.Height <= mezzanineMaxHeight {
			return v
		}
	}
	return variants[len(variants)-1]
}

// buildLadderArgs monta os argumentos do ffmpeg para o ladder. É uma função
// separada para poder ser testada sem executar o ffmpeg. No AV1, não usa
// -profile:v, -level, -keyint_min e -sc_threshold, que só se aplicam ao
// H.264, e desativa a detecção de cortes de cena com -svtav1-params
// tune=0:scd=0.
func buildLadderArgs(p EncodeParams) []string {
	profile := resolveProfile(p.Profile)

	args := []string{"-hide_banner", "-nostdin", "-y"}
	if p.TrimStartSeconds != nil {
		args = append(args, "-ss", formatSeconds(*p.TrimStartSeconds))
	}
	if p.TrimEndSeconds != nil {
		args = append(args, "-to", formatSeconds(*p.TrimEndSeconds))
	}
	args = append(args, "-i", p.InputPath)

	audioInputArgs, audioFilterAppend, audioMapArgs := buildAudioFilter(p.AudioTracks, effectiveDurationSeconds(p))
	args = append(args, audioInputArgs...)

	filterComplex := buildFilterComplex(p.Variants)
	if audioFilterAppend != "" {
		filterComplex += ";" + audioFilterAppend
	}
	args = append(args, "-filter_complex", filterComplex)

	minGOP := p.Variants[0].GOPFrames
	for i, v := range p.Variants {
		args = append(args,
			"-map", fmt.Sprintf("[v%do]", i+1),
			fmt.Sprintf("-c:v:%d", i), profile.Encoder,
			fmt.Sprintf("-crf:v:%d", i), strconv.Itoa(v.CRF),
			fmt.Sprintf("-maxrate:v:%d", i), strconv.FormatInt(v.MaxRateBPS, 10),
			fmt.Sprintf("-bufsize:v:%d", i), strconv.FormatInt(v.BufsizeBPS, 10),
			fmt.Sprintf("-g:v:%d", i), strconv.Itoa(int(v.GOPFrames)),
		)
		if v.GOPFrames < minGOP {
			minGOP = v.GOPFrames
		}
	}
	args = append(args, audioMapArgs...)

	if profile.Codec == CodecAV1 {
		args = append(args, "-preset", profile.Preset)
		if profile.PixFmt != "" {
			args = append(args, "-pix_fmt", profile.PixFmt)
		}
		args = append(args, "-svtav1-params", "tune=0:scd=0")
	} else {
		args = append(args,
			"-preset", profile.Preset, "-profile:v", "high", "-level", "4.2",
			"-keyint_min", strconv.Itoa(int(minGOP)), "-sc_threshold", "0",
		)
	}

	args = append(args, buildHLSArgs(p.Variants)...)

	return args
}

// buildHLSArgs monta os argumentos de empacotamento HLS, que transformam os
// streams já codificados em segmentos fmp4. Só depende da lista de
// variantes: buildVarStreamMap cuida dos nomes.
func buildHLSArgs(variants []Variant) []string {
	return []string{
		"-f", "hls", "-hls_time", strconv.Itoa(HLSTimeSeconds), "-hls_playlist_type", "vod",
		"-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join("%v", "seg-%05d.m4s"),
		"-master_pl_name", "master.m3u8",
		"-var_stream_map", buildVarStreamMap(variants),
		"-progress", "pipe:1", "-nostats",
		filepath.Join("%v", "index.m3u8"),
	}
}

// encodeLadder gera todas as qualidades e o grupo de áudio numa única
// execução do ffmpeg, decodificando o original uma vez só. Roda dentro de
// hlsDir para que os caminhos dos segmentos e de master.m3u8 sejam
// relativos.
func (e *Encoder) encodeLadder(ctx context.Context, p EncodeParams, hlsDir string) error {
	args := buildLadderArgs(p)

	cmd := exec.CommandContext(ctx, e.ffmpegPath, args...)
	cmd.Dir = hlsDir

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("attach ffmpeg stdout: %w", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}
	reportProgress(stdout, p.SourceDurationSeconds, p.OnProgress)
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("ffmpeg ladder encode: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// buildFilterComplex decodifica o original uma vez (split=N) e redimensiona
// cada saída separadamente; sem isso, seriam três decodificações. O filtro
// de fps vale para todas: media.Ladder nunca passa do fps do original,
// então ele só reduz quando é preciso.
func buildFilterComplex(variants []Variant) string {
	labels := make([]string, len(variants))
	for i := range variants {
		labels[i] = fmt.Sprintf("[v%d]", i+1)
	}
	parts := []string{fmt.Sprintf("[0:v]split=%d%s", len(variants), strings.Join(labels, ""))}
	for i, v := range variants {
		parts = append(parts, fmt.Sprintf(
			"[v%d]scale=w=-2:h=%d:force_original_aspect_ratio=decrease:force_divisible_by=2,fps=%d[v%do]",
			i+1, v.Height, v.FPS, i+1,
		))
	}
	return strings.Join(parts, ";")
}

// effectiveDurationSeconds é a duração final depois do ajuste de corte. A
// faixa de silêncio de buildAudioFilter usa esse valor. Como a fonte do
// silêncio não tem fim, sem ele a faixa poderia travar o ffmpeg ou ficar
// com uma duração diferente da do vídeo.
func effectiveDurationSeconds(p EncodeParams) float64 {
	start := 0.0
	if p.TrimStartSeconds != nil {
		start = *p.TrimStartSeconds
	}
	end := p.SourceDurationSeconds
	if p.TrimEndSeconds != nil {
		end = *p.TrimEndSeconds
	}
	if d := end - start; d > 0 {
		return d
	}
	return 0
}

// buildAudioFilter monta a parte de áudio do comando, em três pedaços: as
// entradas extras (só o silêncio precisa de uma), o trecho de
// -filter_complex (vazio se não houver o que misturar) e os argumentos
// finais de -map e -c:a.
//
//   - 0 faixas: gera silêncio estéreo com `anullsrc`, limitado à duração do
//     vídeo. Sem ele, `-map a:0` não encontraria nada e faria o ffmpeg
//     falhar.
//   - 1 faixa: usa a própria faixa, sem mistura.
//   - 2 ou mais: soma todas sem reduzir o volume (`normalize=0`) e usa um
//     limitador para não saturar. Antes, `aformat` iguala o formato das
//     faixas, porque o amix exige isso e o microfone costuma ser mono
//     enquanto o som do jogo é estéreo. `duration=longest` e
//     `dropout_transition=0` são explícitos para não depender dos valores
//     padrão do amix.
func buildAudioFilter(tracks int32, durationSeconds float64) (inputArgs []string, filterAppend string, mapArgs []string) {
	switch {
	case tracks <= 0:
		inputArgs = []string{"-f", "lavfi", "-i", "anullsrc=channel_layout=stereo:sample_rate=48000"}
		filterAppend = fmt.Sprintf("[1:a]atrim=duration=%s,asetpts=PTS-STARTPTS[aout]", formatSeconds(durationSeconds))
		mapArgs = []string{"-map", "[aout]", "-c:a", "aac", "-b:a", "128k", "-ac", "2"}
	case tracks == 1:
		mapArgs = []string{"-map", "a:0", "-c:a", "aac", "-b:a", "128k", "-ac", "2"}
	default:
		labels := make([]string, tracks)
		parts := make([]string, tracks)
		for i := int32(0); i < tracks; i++ {
			labels[i] = fmt.Sprintf("[a%d]", i)
			parts[i] = fmt.Sprintf(
				"[0:a:%d]aformat=sample_fmts=fltp:sample_rates=48000:channel_layouts=stereo[a%d]",
				i, i,
			)
		}
		mix := fmt.Sprintf(
			"%samix=inputs=%d:duration=longest:dropout_transition=0:normalize=0,alimiter=limit=0.891[aout]",
			strings.Join(labels, ""), tracks,
		)
		filterAppend = strings.Join(append(parts, mix), ";")
		mapArgs = []string{"-map", "[aout]", "-c:a", "aac", "-b:a", "128k", "-ac", "2"}
	}
	return inputArgs, filterAppend, mapArgs
}

// buildVarStreamMap liga todas as qualidades de vídeo a um único grupo de
// áudio ("aud"), para não guardar o mesmo áudio três vezes.
func buildVarStreamMap(variants []Variant) string {
	parts := make([]string, 0, len(variants)+1)
	for i, v := range variants {
		parts = append(parts, fmt.Sprintf("v:%d,agroup:aud,name:%s", i, v.Name))
	}
	parts = append(parts, fmt.Sprintf("a:0,agroup:aud,name:%s,default:yes", audioName))
	return strings.Join(parts, " ")
}

// reportProgress lê a saída `-progress pipe:1` do ffmpeg e chama onProgress
// com a porcentagem calculada a partir de out_time_ms. Lê até o fim mesmo
// com onProgress nulo, para que o ffmpeg não trave com o pipe cheio.
func reportProgress(stdout io.Reader, totalSeconds float64, onProgress func(int)) {
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		if onProgress == nil || totalSeconds <= 0 {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key != "out_time_ms" {
			continue
		}
		ms, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			continue
		}
		pct := int(float64(ms) / 1000 / 1000 / totalSeconds * 100)
		if pct > 100 {
			pct = 100
		}
		if pct < 0 {
			pct = 0
		}
		onProgress(pct)
	}
}

// measureRenditions calcula as dimensões reais de cada qualidade, com a
// mesma conta do filtro `scale=-2:H`, e soma os bytes gravados pelo ffmpeg.
func measureRenditions(hlsDir string, variants []Variant, sourceWidth, sourceHeight int32) ([]RenditionOutput, error) {
	out := make([]RenditionOutput, len(variants))
	for i, v := range variants {
		dir := filepath.Join(hlsDir, v.Name)
		width := widthForHeight(sourceWidth, sourceHeight, v.Height)
		bytes, err := dirSize(dir)
		if err != nil {
			return nil, fmt.Errorf("measure rendition %q: %w", v.Name, err)
		}
		out[i] = RenditionOutput{
			Name:            v.Name,
			Width:           width,
			Height:          v.Height,
			FPS:             v.FPS,
			BandwidthBPS:    int32(v.MaxRateBPS),
			PlaylistRelPath: filepath.ToSlash(filepath.Join("hls", v.Name, "index.m3u8")),
			Bytes:           bytes,
		}
	}
	return out, nil
}

// buildMezzanine gera o mezanino a partir da qualidade HLS de até 720p, sem
// recodificar (`-c copy`). Se ele ficar maior que a versão feita a partir
// do original, usa essa versão (mezzanine_from_source). As duas usam
// +faststart.
//
// A versão feita da variante HLS já tem o áudio misturado. Na feita do
// original com 2 ou mais faixas, só copiar deixaria o áudio diferente do
// HLS, então remuxSourceWithMixedAudio recodifica só o áudio, com
// buildAudioFilter.
func (e *Encoder) buildMezzanine(ctx context.Context, p EncodeParams, hlsDir string) (relPath string, bytes int64, fromSource bool, err error) {
	src := mezzanineVariant(p.Variants)
	fromVariant := filepath.Join(p.OutputDir, "mezzanine-from-variant.mp4")
	if err := e.remuxVariantWithAudio(ctx, hlsDir, p.Variants, src, fromVariant); err != nil {
		return "", 0, false, fmt.Errorf("remux mezzanine from %s: %w", src.Name, err)
	}
	variantSize, err := fileSize(fromVariant)
	if err != nil {
		return "", 0, false, err
	}

	fromSourceFile := filepath.Join(p.OutputDir, "mezzanine-from-source.mp4")
	if p.AudioTracks >= 2 {
		err = e.remuxSourceWithMixedAudio(ctx, p, fromSourceFile)
	} else {
		err = e.remux(ctx, p.InputPath, fromSourceFile)
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("remux mezzanine from source: %w", err)
	}
	sourceSize, err := fileSize(fromSourceFile)
	if err != nil {
		return "", 0, false, err
	}

	dest := filepath.Join(p.OutputDir, "mezzanine.mp4")
	if sourceSize+mezzanineSourceWinSlack < variantSize {
		_ = os.Remove(fromVariant)
		if err := os.Rename(fromSourceFile, dest); err != nil {
			return "", 0, false, fmt.Errorf("finalize source-based mezzanine: %w", err)
		}
		return "mezzanine.mp4", sourceSize, true, nil
	}
	_ = os.Remove(fromSourceFile)
	if err := os.Rename(fromVariant, dest); err != nil {
		return "", 0, false, fmt.Errorf("finalize variant-based mezzanine: %w", err)
	}
	return "mezzanine.mp4", variantSize, false, nil
}

// remuxVariantWithAudio junta uma qualidade de vídeo e o áudio
// compartilhado num único mp4.
//
// A playlist de uma qualidade (hls/<nome>/index.m3u8) não inclui o áudio:
// ele tem uma playlist própria (hls/audio/), ligada às qualidades só em
// master.m3u8. Por isso a função lê master.m3u8 e seleciona o vídeo pela
// posição em variants, a mesma ordem de buildVarStreamMap, e o único stream
// de áudio. Usar só a playlist da qualidade geraria um mezanino sem som.
func (e *Encoder) remuxVariantWithAudio(ctx context.Context, hlsDir string, variants []Variant, target Variant, out string) error {
	videoIndex := -1
	for i, v := range variants {
		if v.Name == target.Name {
			videoIndex = i
			break
		}
	}
	if videoIndex < 0 {
		return fmt.Errorf("variant %q not found in ladder", target.Name)
	}

	cmd := exec.CommandContext(ctx, e.ffmpegPath,
		"-hide_banner", "-nostdin", "-y",
		"-i", filepath.Join(hlsDir, "master.m3u8"),
		"-map", fmt.Sprintf("0:v:%d", videoIndex), "-map", "0:a:0",
		"-c", "copy", "-movflags", "+faststart", out,
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (e *Encoder) remux(ctx context.Context, in, out string) error {
	cmd := exec.CommandContext(ctx, e.ffmpegPath,
		"-hide_banner", "-nostdin", "-y",
		"-i", in, "-c", "copy", "-movflags", "+faststart", out,
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// remuxSourceWithMixedAudio gera o mezanino a partir de um original com 2 ou
// mais faixas de áudio. O vídeo é só copiado, o que mantém o arquivo
// pequeno; o áudio passa pela mistura de buildAudioFilter.
func (e *Encoder) remuxSourceWithMixedAudio(ctx context.Context, p EncodeParams, out string) error {
	_, filterAppend, mapArgs := buildAudioFilter(p.AudioTracks, effectiveDurationSeconds(p))

	args := []string{"-hide_banner", "-nostdin", "-y", "-i", p.InputPath}
	if filterAppend != "" {
		args = append(args, "-filter_complex", filterAppend)
	}
	args = append(args, "-map", "0:v:0", "-c:v", "copy")
	args = append(args, mapArgs...)
	args = append(args, "-movflags", "+faststart", out)

	cmd := exec.CommandContext(ctx, e.ffmpegPath, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// poster gera poster.jpg, de preferência com a capa escolhida pelo usuário.
// Se ela não existir ou não puder ser recodificada, usa um quadro do vídeo
// (extractPoster), porque um problema na capa não deve fazer a
// transcodificação falhar.
func (e *Encoder) poster(ctx context.Context, p EncodeParams) (relPath string, fromUser bool, err error) {
	if p.UserPosterPath != "" {
		if relPath, err := e.reencodeUserPoster(ctx, p); err == nil {
			return relPath, true, nil
		}
	}
	relPath, err = e.extractPoster(ctx, p)
	return relPath, false, err
}

// reencodeUserPoster recodifica em JPEG a capa escolhida pelo usuário. O
// arquivo recebido nunca é publicado como veio: recodificar elimina
// metadados e conteúdo embutido. A capa é ajustada às dimensões do vídeo,
// como a de extractPoster, e force_original_aspect_ratio=decrease evita que
// ela seja esticada.
func (e *Encoder) reencodeUserPoster(ctx context.Context, p EncodeParams) (string, error) {
	dest := filepath.Join(p.OutputDir, "poster.jpg")
	args := buildPosterReencodeArgs(p.UserPosterPath, dest, p.SourceWidth, p.SourceHeight)
	cmd := exec.CommandContext(ctx, e.ffmpegPath, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("reencode user poster: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return "poster.jpg", nil
}

// buildPosterReencodeArgs monta os argumentos de reencodeUserPoster. É uma
// função separada para poder ser testada sem executar o ffmpeg.
func buildPosterReencodeArgs(srcPath, destPath string, sourceWidth, sourceHeight int32) []string {
	return []string{
		"-hide_banner", "-nostdin", "-y",
		"-i", srcPath,
		"-vf", fmt.Sprintf("scale=w=%d:h=%d:force_original_aspect_ratio=decrease:force_divisible_by=2", sourceWidth, sourceHeight),
		"-frames:v", "1", "-update", "1", "-q:v", "2",
		destPath,
	}
}

// extractPoster extrai um quadro a 10% da duração, porque o começo de um
// clipe costuma ser uma tela preta ou uma transição.
func (e *Encoder) extractPoster(ctx context.Context, p EncodeParams) (string, error) {
	seek := p.SourceDurationSeconds * 0.1
	dest := filepath.Join(p.OutputDir, "poster.jpg")
	cmd := exec.CommandContext(ctx, e.ffmpegPath,
		"-hide_banner", "-nostdin", "-y",
		"-ss", formatSeconds(seek), "-i", p.InputPath,
		"-frames:v", "1", "-update", "1", "-q:v", "2", dest,
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("extract poster: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return "poster.jpg", nil
}

func formatSeconds(s float64) string {
	return strconv.FormatFloat(s, 'f', 3, 64)
}

func fileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("stat %s: %w", path, err)
	}
	return info.Size(), nil
}

func dirSize(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("read dir %s: %w", dir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var total int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return 0, fmt.Errorf("stat %s: %w", entry.Name(), err)
		}
		total += info.Size()
	}
	return total, nil
}

// widthForHeight calcula a largura gerada pelo filtro
// `scale=w=-2:h=height:force_divisible_by=2`, sem outra chamada ao ffprobe.
// Mantém a proporção do original e arredonda para o número par mais
// próximo, como o ffmpeg: 1280x720 reduzido para 480 de altura dá 854 de
// largura, e não 852.
func widthForHeight(sourceWidth, sourceHeight, height int32) int32 {
	if sourceHeight == 0 {
		return 0
	}
	raw := float64(height) * float64(sourceWidth) / float64(sourceHeight)
	return int32(math.Round(raw/2) * 2)
}
