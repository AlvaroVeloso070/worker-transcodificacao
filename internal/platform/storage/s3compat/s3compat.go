// Package s3compat é a única implementação de media.BlobStore. Usa o
// aws-sdk-go-v2 e funciona com qualquer provedor compatível com S3: só muda
// a configuração, sem código específico para cada um.
//
// Importa internal/media só pelos tipos que aparecem em BlobStore
// (PutOptions e ObjectInfo) e pelos erros; nenhuma regra de negócio fica
// aqui.
package s3compat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
)

// Config configura o acesso ao storage (WORKER_STORAGE_*). PublicBaseURL é
// independente de Endpoint, porque o endereço público pode ser outro.
type Config struct {
	Endpoint        string
	AccessKeyID     string
	SecretAccessKey string
	Region          string
	PathStyle       bool
	PublicBaseURL   string
}

// Client implementa media.BlobStore.
type Client struct {
	s3            *s3.Client
	publicBaseURL string
}

var _ media.BlobStore = (*Client)(nil)

// NewClient cria um Client a partir de cfg, sem abrir conexão.
func NewClient(cfg Config) *Client {
	s3Client := s3.New(s3.Options{
		Region:       cfg.Region,
		BaseEndpoint: aws.String(cfg.Endpoint),
		UsePathStyle: cfg.PathStyle,
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
	})

	return &Client{
		s3:            s3Client,
		publicBaseURL: strings.TrimRight(cfg.PublicBaseURL, "/"),
	}
}

// Put implementa media.BlobStore.
func (c *Client) Put(ctx context.Context, bucket, key string, r io.Reader, opts media.PutOptions) error {
	input := &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: r}
	if opts.ContentType != "" {
		input.ContentType = aws.String(opts.ContentType)
	}
	if opts.CacheControl != "" {
		input.CacheControl = aws.String(opts.CacheControl)
	}
	if _, err := c.s3.PutObject(ctx, input); err != nil {
		return fmt.Errorf("put %s/%s: %w", bucket, key, err)
	}
	return nil
}

// Get implementa media.BlobStore. Quem chama precisa fechar o conteúdo.
// Devolve media.ErrObjectNotFound se o objeto não existir.
func (c *Client) Get(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		if isNotFound(err) {
			return nil, media.ErrObjectNotFound
		}
		return nil, fmt.Errorf("get %s/%s: %w", bucket, key, err)
	}
	return out.Body, nil
}

// Stat implementa media.BlobStore. Devolve media.ErrObjectNotFound se o
// objeto não existir.
func (c *Client) Stat(ctx context.Context, bucket, key string) (media.ObjectInfo, error) {
	out, err := c.s3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		if isNotFound(err) {
			return media.ObjectInfo{}, media.ErrObjectNotFound
		}
		return media.ObjectInfo{}, fmt.Errorf("stat %s/%s: %w", bucket, key, err)
	}
	info := media.ObjectInfo{Key: key, ETag: unquoteETag(out.ETag)}
	if out.ContentLength != nil {
		info.Size = *out.ContentLength
	}
	return info, nil
}

// List implementa media.BlobStore.
func (c *Client) List(ctx context.Context, bucket, prefix string) ([]media.ObjectInfo, error) {
	var objects []media.ObjectInfo
	paginator := s3.NewListObjectsV2Paginator(c.s3, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(prefix),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list %s/%s: %w", bucket, prefix, err)
		}
		for _, obj := range page.Contents {
			info := media.ObjectInfo{Key: aws.ToString(obj.Key), ETag: unquoteETag(obj.ETag)}
			if obj.Size != nil {
				info.Size = *obj.Size
			}
			objects = append(objects, info)
		}
	}
	return objects, nil
}

// DeletePrefix implementa media.BlobStore e percorre todas as páginas: tanto
// ListObjectsV2 quanto DeleteObjects aceitam no máximo 1000 chaves por
// chamada.
func (c *Client) DeletePrefix(ctx context.Context, bucket, prefix string) error {
	paginator := s3.NewListObjectsV2Paginator(c.s3, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(prefix),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list %s/%s for deletion: %w", bucket, prefix, err)
		}
		if len(page.Contents) == 0 {
			continue
		}
		ids := make([]types.ObjectIdentifier, len(page.Contents))
		for i, obj := range page.Contents {
			ids[i] = types.ObjectIdentifier{Key: obj.Key}
		}
		if _, err := c.s3.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(bucket),
			Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)},
		}); err != nil {
			return fmt.Errorf("delete objects under %s/%s: %w", bucket, prefix, err)
		}
	}
	return nil
}

// CreateBucketIfNotExists cria o bucket e não devolve erro se ele já
// existir. É usada por `clipctl init` e pelos testes.
func (c *Client) CreateBucketIfNotExists(ctx context.Context, bucket string) error {
	_, err := c.s3.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	if err == nil {
		return nil
	}
	var owned *types.BucketAlreadyOwnedByYou
	var exists *types.BucketAlreadyExists
	if errors.As(err, &owned) || errors.As(err, &exists) {
		return nil
	}
	return fmt.Errorf("create bucket %s: %w", bucket, err)
}

// PublicURL implementa media.BlobStore. Ignora o bucket porque só o de mídia
// pode ser público, e WORKER_MEDIA_PUBLIC_BASE_URL já aponta para ele.
func (c *Client) PublicURL(_, key string) string {
	return c.publicBaseURL + "/" + key
}

func unquoteETag(etag *string) string {
	return strings.Trim(aws.ToString(etag), `"`)
}

func isNotFound(err error) bool {
	var nf *types.NotFound
	if errors.As(err, &nf) {
		return true
	}
	var respErr *smithyhttp.ResponseError
	return errors.As(err, &respErr) && respErr.HTTPStatusCode() == 404
}
