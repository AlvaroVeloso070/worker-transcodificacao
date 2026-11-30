#!/usr/bin/env bash
# Gera os vídeos usados nos testes. Todo o conteúdo é sintético (fontes lavfi
# do ffmpeg): não há gravação, imagem nem áudio de terceiros.
set -euo pipefail

FFMPEG="${WORKER_TEST_FFMPEG_PATH:-ffmpeg}"
DESTINO="$(cd "$(dirname "$0")/.." && pwd)/internal/platform/transcode/testdata"
mkdir -p "$DESTINO"

VIDEO=(-f lavfi -i "testsrc=size=1280x720:rate=30:duration=5")
TOM=(-f lavfi -i "sine=frequency=440:sample_rate=48000:duration=5")
SILENCIO=(-f lavfi -t 5 -i "anullsrc=channel_layout=mono:sample_rate=44100")
H264=(-c:v libx264 -preset medium -pix_fmt yuv420p -g 60)
SAIDA=(-map_metadata -1 -fflags +bitexact -flags:v +bitexact -flags:a +bitexact -movflags +faststart)

executar() { "$FFMPEG" -hide_banner -loglevel error -nostdin -y "$@"; }

# 5s, 1280x720, 30 fps, uma faixa de áudio.
executar "${VIDEO[@]}" -f lavfi -i "sine=frequency=440:sample_rate=44100:duration=5" \
  -map 0:v -map 1:a "${H264[@]}" -c:a aac "${SAIDA[@]}" "$DESTINO/sample.mp4"

# Sem nenhuma faixa de áudio.
executar "${VIDEO[@]}" -map 0:v "${H264[@]}" "${SAIDA[@]}" "$DESTINO/mute.mp4"

# Duas faixas, uma em silêncio e outra com som, nas duas ordens possíveis.
executar "${VIDEO[@]}" "${SILENCIO[@]}" "${TOM[@]}" \
  -map 0:v -map 1:a -map 2:a "${H264[@]}" -c:a aac "${SAIDA[@]}" "$DESTINO/two-track-silent-then-tone.mp4"
executar "${VIDEO[@]}" "${TOM[@]}" "${SILENCIO[@]}" \
  -map 0:v -map 1:a -map 2:a "${H264[@]}" -c:a aac "${SAIDA[@]}" "$DESTINO/two-track-tone-then-silent.mp4"

# Só áudio, sem vídeo.
executar -f lavfi -i "sine=frequency=440:sample_rate=44100:duration=2" \
  -c:a aac "${SAIDA[@]}" "$DESTINO/audio-only.m4a"
