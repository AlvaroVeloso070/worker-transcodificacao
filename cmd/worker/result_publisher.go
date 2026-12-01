// Publicação do resultado de um job no bucket de mídia.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

// resultPublisher publica em bucket os arquivos gerados por Encode.
type resultPublisher struct {
	blobs  media.BlobStore
	bucket string
}

// publish limpa o destino, publica nele os arquivos de outputDir e devolve o
// total de bytes publicados. confirmOwner roda logo antes da limpeza, que
// apagaria os arquivos de um novo dono. Se ela ou a limpeza falhar, nada é
// publicado.
func (p *resultPublisher) publish(ctx context.Context, job media.TranscodeJob, outputDir string, result transcode.Result, confirmOwner func(context.Context) error) (int64, error) {
	if err := confirmOwner(ctx); err != nil {
		return 0, fmt.Errorf("confirm job owner: %w", err)
	}
	// Idempotência: uma tentativa anterior pode ter parado no meio da
	// publicação. Limpar o destino antes evita que sobrem segmentos dela, e
	// por isso não dá para publicar se a limpeza falhar.
	if err := p.blobs.DeletePrefix(ctx, p.bucket, job.StoragePrefix); err != nil {
		return 0, fmt.Errorf("clear destination %s: %w", job.StoragePrefix, err)
	}

	return p.upload(ctx, job, outputDir, result)
}

// upload envia os arquivos de outputDir nesta ordem: mezanino e capa, que
// não fazem parte do HLS; segmentos de cada qualidade; playlists de cada
// qualidade; e, por último, a playlist principal. Uma playlist que aponta
// para segmentos que ainda não existem é pior que uma desatualizada. O grupo
// de áudio (result.AudioRelPath, hls/audio/) segue a mesma ordem, porque
// todas as qualidades dependem dele.
func (p *resultPublisher) upload(ctx context.Context, job media.TranscodeJob, outputDir string, result transcode.Result) (int64, error) {
	var total int64
	uploadAll := func(relPaths ...string) error {
		for _, relPath := range relPaths {
			size, err := p.uploadFile(ctx, job, outputDir, relPath)
			if err != nil {
				return err
			}
			total += size
		}
		return nil
	}

	if err := uploadAll(result.MezzanineRelPath, result.PosterRelPath); err != nil {
		return 0, err
	}

	playlists := make([]string, 0, len(result.Renditions)+1)
	for _, rendition := range result.Renditions {
		playlists = append(playlists, rendition.PlaylistRelPath)
	}
	playlists = append(playlists, result.AudioRelPath)

	for _, playlist := range playlists {
		segments, err := segmentPaths(outputDir, playlist)
		if err != nil {
			return 0, err
		}
		if err := uploadAll(segments...); err != nil {
			return 0, err
		}
	}

	if err := uploadAll(playlists...); err != nil {
		return 0, err
	}
	if err := uploadAll(result.MasterRelPath); err != nil {
		return 0, err
	}
	return total, nil
}

// uploadFile envia um arquivo de outputDir e devolve o tamanho dele.
func (p *resultPublisher) uploadFile(ctx context.Context, job media.TranscodeJob, outputDir, relPath string) (int64, error) {
	localPath := filepath.Join(outputDir, filepath.FromSlash(relPath))
	info, err := os.Stat(localPath)
	if err != nil {
		return 0, fmt.Errorf("stat %s: %w", relPath, err)
	}
	f, err := os.Open(localPath)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", relPath, err)
	}
	defer func() { _ = f.Close() }()

	key := job.StoragePrefix + relPath
	if err := p.blobs.Put(ctx, p.bucket, key, f, media.PutOptions{
		ContentType:  contentTypeFor(relPath),
		CacheControl: "public, max-age=31536000, immutable",
	}); err != nil {
		return 0, fmt.Errorf("upload %s: %w", relPath, err)
	}
	return info.Size(), nil
}

// segmentPaths lista os arquivos que estão na mesma pasta de uma playlist,
// menos a própria playlist (index.m3u8): as playlists vão depois de todos os
// segmentos.
func segmentPaths(outputDir, playlistRelPath string) ([]string, error) {
	dir := filepath.ToSlash(filepath.Dir(playlistRelPath))
	entries, err := os.ReadDir(filepath.Join(outputDir, filepath.FromSlash(dir)))
	if err != nil {
		return nil, fmt.Errorf("read variant dir %s: %w", dir, err)
	}

	var paths []string
	for _, entry := range entries {
		if entry.Name() != "index.m3u8" {
			paths = append(paths, dir+"/"+entry.Name())
		}
	}
	return paths, nil
}

func contentTypeFor(relPath string) string {
	switch {
	case strings.HasSuffix(relPath, ".m3u8"):
		return "application/vnd.apple.mpegurl"
	case strings.HasSuffix(relPath, ".mp4"):
		return "video/mp4"
	case strings.HasSuffix(relPath, ".m4s"):
		return "video/iso.segment"
	case strings.HasSuffix(relPath, ".jpg"):
		return "image/jpeg"
	default:
		return "application/octet-stream"
	}
}
