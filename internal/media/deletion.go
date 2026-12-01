package media

import (
	"time"

	"github.com/google/uuid"
)

// Deletion é um pedido de remoção de um prefixo do storage, guardado em
// media_deletions. A remoção só precisa de Bucket e Prefix; ClipID é
// informativo.
type Deletion struct {
	ID        uuid.UUID
	ClipID    *uuid.UUID
	Bucket    string
	Prefix    string
	Attempts  int16
	RunAfter  time.Time
	LastError *string
}

// maxDeletionBackoff é a espera máxima entre as tentativas de uma exclusão
// que falha. Ao contrário dos jobs de transcodificação, uma falha comum de
// DeletePrefix (FailDeletion) nunca é definitiva, porque um arquivo que
// sobra continua ocupando espaço: as tentativas continuam, com esperas
// maiores. A exceção é o limite do reaper (maxDeletionReapAttempts, em
// postgres.go): uma exclusão que sempre derruba o worker passa para
// 'failed'. Esse caso é diferente de "DeletePrefix continua falhando" e não
// muda a regra de tentar para sempre.
const maxDeletionBackoff = time.Hour

// nextDeletionRunAfter calcula quando uma exclusão que falhou pode ser
// repetida. count é o número de falhas comuns (attempts) ou de leases
// vencidos (expired_leases), conforme o que acabou de acontecer. Usa a
// fórmula de nextRunAfter (2^count * 30s), com a espera limitada a
// maxDeletionBackoff.
func nextDeletionRunAfter(count int16) time.Time {
	shift := count
	if shift > 12 { // 2^12*30s ≈ 34h, já bem acima de maxDeletionBackoff;
		shift = 12 // o limite também evita overflow no deslocamento.
	}
	backoff := time.Duration(1<<uint(shift)) * 30 * time.Second
	if backoff > maxDeletionBackoff {
		backoff = maxDeletionBackoff
	}
	return time.Now().Add(backoff)
}
