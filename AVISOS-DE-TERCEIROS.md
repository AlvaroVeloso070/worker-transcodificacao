# Avisos de terceiros

## FFmpeg e FFprobe

A imagem Docker deste projeto inclui os binários `ffmpeg` e `ffprobe` 9.0, sem
modificações, copiados da imagem
[`mwader/static-ffmpeg:9.0`](https://hub.docker.com/r/mwader/static-ffmpeg)
(`sha256:b90574a4e2ae62b763c39c384526689e7eb435da6398f4fb3f6c3f1c6a14ce33`).

Eles foram compilados com `--enable-gpl --enable-version3`, sem
`--enable-nonfree`, e são distribuídos sob a **GNU GPL, versão 3 ou
posterior**: <https://www.gnu.org/licenses/gpl-3.0.html>.

Código-fonte:

- FFmpeg 9.0: <https://ffmpeg.org/releases/>
- Receita de compilação, com as versões e os endereços das bibliotecas
  incluídas (x264, x265, SVT-AV1 e outras):
  <https://github.com/wader/static-ffmpeg>

O worker executa esses binários como processos separados. O código deste
repositório está sob a licença MIT (arquivo `LICENSE`).
