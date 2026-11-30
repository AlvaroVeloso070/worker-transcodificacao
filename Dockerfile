# Cada imagem base é fixada pelo digest: uma tag pode passar a apontar para
# outro conteúdo, o digest não. A tag fica só para facilitar a leitura.
FROM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/worker ./cmd/migrate ./cmd/clipctl

# ffmpeg e ffprobe estáticos. A licença (GPLv3) está em
# AVISOS-DE-TERCEIROS.md, que também vai dentro da imagem.
FROM mwader/static-ffmpeg:9.0@sha256:b90574a4e2ae62b763c39c384526689e7eb435da6398f4fb3f6c3f1c6a14ce33 AS ffmpeg

# `nonroot` usa o UID 65532. O diretório temporário do worker fica em
# /var/tmp, onde esse usuário pode escrever. A imagem não tem shell.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
LABEL org.opencontainers.image.source="https://github.com/AlvaroVeloso070/worker-transcodificacao"
LABEL org.opencontainers.image.description="Worker de transcodificação de vídeo para HLS"
COPY LICENSE AVISOS-DE-TERCEIROS.md /licencas/
COPY --from=ffmpeg /ffmpeg /ffprobe /usr/local/bin/
COPY --from=build /out/worker /out/migrate /out/clipctl /
ENTRYPOINT ["/worker"]
