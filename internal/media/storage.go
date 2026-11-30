package media

import (
	"context"
	"io"
)

// PutOptions são os metadados gravados com o objeto: o tipo do conteúdo e a
// política de cache dos arquivos publicados, que nunca mudam.
type PutOptions struct {
	ContentType  string
	CacheControl string
}

// ObjectInfo descreve um objeto do storage, como em Stat e List.
type ObjectInfo struct {
	Key  string
	Size int64
	ETag string
}

// BlobStore abstrai um storage compatível com S3. A implementação fica em
// internal/platform/storage/s3compat, o único pacote que conhece o SDK.
type BlobStore interface {
	Put(ctx context.Context, bucket, key string, r io.Reader, opts PutOptions) error
	// Get devolve o conteúdo do objeto, e quem chama precisa fechá-lo.
	// Devolve ErrObjectNotFound se o objeto não existir.
	Get(ctx context.Context, bucket, key string) (io.ReadCloser, error)
	Stat(ctx context.Context, bucket, key string) (ObjectInfo, error)
	List(ctx context.Context, bucket, prefix string) ([]ObjectInfo, error)
	DeletePrefix(ctx context.Context, bucket, prefix string) error
	PublicURL(bucket, key string) string
}
