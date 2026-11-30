// Package media é o domínio do projeto: a mídia de cada clipe, a fila de
// transcodificação e a fila de exclusão.
package media

import (
	"time"

	"github.com/google/uuid"
)

// Status corresponde ao enum media_status.
type Status string

// Valores de Status, na ordem em que um clipe passa por eles.
const (
	StatusAwaitingUpload Status = "awaiting_upload"
	StatusQueued         Status = "queued"
	StatusTranscoding    Status = "transcoding"
	StatusReady          Status = "ready"
	StatusFailed         Status = "failed"
)

// Rendition é uma qualidade HLS de uma mídia pronta, nunca acima da altura
// nem do fps do original.
type Rendition struct {
	Name         string
	Width        int32
	Height       int32
	FPS          int32
	BandwidthBPS int32
	// PlaylistKey é a chave da playlist (index.m3u8) no storage. Service.Get
	// preenche PlaylistURL a partir dela.
	PlaylistKey string
	PlaylistURL string
}

// Asset é a mídia de um clipe. A maioria dos campos fica nula até a etapa
// correspondente terminar.
type Asset struct {
	ClipID          uuid.UUID
	Status          Status
	DurationSeconds *int32
	Width           *int32
	Height          *int32
	FPS             *int32
	ErrorMessage    *string
	ReadyAt         *time.Time
	Renditions      []Rendition
	// Progress é o progresso do job ativo, de 0 a 100. Só é preenchido com
	// Status em StatusQueued ou StatusTranscoding.
	Progress *int32
	// QueuePosition é a posição na fila, a partir de 1, na ordem de
	// created_at e id. É nula se o clipe não tiver um job na fila.
	QueuePosition *int32

	// Chaves no storage, nulas até a mídia ficar pronta. Repository.Get as
	// preenche, e Service.Get as converte nas URLs abaixo.
	HLSMasterKey *string
	MezzanineKey *string
	PosterKey    *string

	// SourceKey é a chave do original no bucket de entrada. Ela continua
	// preenchida depois que o worker apaga o arquivo, então a de uma mídia
	// `ready` aponta para algo que não existe mais. Service.EnqueueDeletion a
	// usa para apagar o original de um clipe que não chegou a `ready`.
	SourceKey *string

	// URLs públicas, preenchidas por Service.Get quando a chave
	// correspondente existe.
	HLSMasterURL *string
	MezzanineURL *string
	PosterURL    *string

	// VideoCodec é o codec da mídia. Antes do fim da transcodificação, traz o
	// valor padrão da coluna, CodecH264.
	VideoCodec VideoCodec

	// AudioTrackCount é o número de faixas de áudio do original e serve para
	// diagnóstico. 0 significa que não havia áudio ou que a mídia ainda não
	// foi transcodificada.
	AudioTrackCount int32
}
