package media

import "errors"

// Erros do domínio.
var (
	// ErrNotFound indica que o clipe não existe ou não tem mídia.
	ErrNotFound = errors.New("media: not found")
	// ErrObjectNotFound indica que o objeto não existe no storage. Faz parte
	// do contrato de BlobStore, seja qual for a implementação.
	ErrObjectNotFound = errors.New("media: object not found")
	// ErrNoTranscodeJobAvailable indica que não há job a executar agora. Não é
	// uma falha: basta tentar de novo mais tarde.
	ErrNoTranscodeJobAvailable = errors.New("media: no transcode job available")
	// ErrTranscodeJobNotFound indica que o job não existe ou que o lease não
	// é mais do worker que fez a chamada.
	ErrTranscodeJobNotFound = errors.New("media: transcode job not found")
	// ErrDeletionNotFound indica que não há exclusão com esse id.
	ErrDeletionNotFound = errors.New("media: deletion not found")
)
