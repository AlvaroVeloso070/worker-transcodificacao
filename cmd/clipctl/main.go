// Command clipctl é a ferramenta de linha de comando que alimenta o worker.
// No projeto de origem quem cria os jobs é a API; aqui, ela faz esse papel.
//
//	clipctl init                              cria os buckets
//	clipctl enqueue --file V [--duration N]   envia um vídeo e cria o job
//	clipctl status --clip ID                  mostra o estado da mídia
//	clipctl delete --clip ID                  apaga o clipe e seus arquivos
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/config"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/storage/s3compat"
)

var errUsage = errors.New("uso: clipctl init | enqueue --file VIDEO [--duration SEGUNDOS] | status --clip ID | delete --clip ID")

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "clipctl:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}

	flags := flag.NewFlagSet("clipctl "+args[0], flag.ContinueOnError)
	file := flags.String("file", "", "caminho do vídeo (mp4, mov ou mkv)")
	duration := flags.Int("duration", 0, "duração declarada em segundos; 0 não declara")
	clip := flags.String("clip", "", "id do clipe")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	blobs := s3compat.NewClient(s3compat.Config{
		Endpoint:        cfg.StorageEndpoint,
		AccessKeyID:     cfg.StorageAccessKeyID,
		SecretAccessKey: cfg.StorageSecretAccessKey,
		Region:          cfg.StorageRegion,
		PathStyle:       cfg.StoragePathStyle,
		PublicBaseURL:   cfg.MediaPublicBaseURL,
	})

	if args[0] == "init" {
		for _, bucket := range []string{cfg.StorageIngestBucket, cfg.StorageMediaBucket} {
			if err := blobs.CreateBucketIfNotExists(ctx, bucket); err != nil {
				return err
			}
		}
		return nil
	}

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("conectar ao banco: %w", err)
	}
	defer pool.Close()
	svc := media.NewService(media.NewPostgresRepository(pool), blobs, media.ServiceConfig{
		IngestBucket: cfg.StorageIngestBucket,
		MediaBucket:  cfg.StorageMediaBucket,
	})

	switch args[0] {
	case "enqueue":
		result, err := enqueue(ctx, pool, blobs, cfg.StorageIngestBucket, *file, *duration)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(result)
	case "status":
		clipID, err := uuid.Parse(*clip)
		if err != nil {
			return fmt.Errorf("id de clipe inválido: %w", err)
		}
		asset, err := svc.Get(ctx, clipID)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(asset)
	case "delete":
		clipID, err := uuid.Parse(*clip)
		if err != nil {
			return fmt.Errorf("id de clipe inválido: %w", err)
		}
		return deleteClip(ctx, pool, svc, clipID)
	default:
		return errUsage
	}
}
