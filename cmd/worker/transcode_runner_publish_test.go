// Testes da ordem de publicação dos arquivos no storage.
package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/transcode"
)

// A playlist principal precisa ser sempre a última a ser publicada.
func TestUploadResult_PublishesMasterLast(t *testing.T) {
	outputDir := t.TempDir()
	writeFixtureFile := func(rel string, body string) {
		full := filepath.Join(outputDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o644))
	}
	writeFixtureFile("mezzanine.mp4", "mezzanine")
	writeFixtureFile("poster.jpg", "poster")
	for _, dir := range []string{"hls/720p30", "hls/480p30", "hls/audio"} {
		writeFixtureFile(dir+"/init.mp4", "init")
		writeFixtureFile(dir+"/seg-00000.m4s", "seg")
		writeFixtureFile(dir+"/index.m3u8", "#EXTM3U")
	}
	writeFixtureFile("hls/master.m3u8", "#EXTM3U")

	result := transcode.Result{
		Renditions: []transcode.RenditionOutput{
			{Name: "720p30", PlaylistRelPath: "hls/720p30/index.m3u8"},
			{Name: "480p30", PlaylistRelPath: "hls/480p30/index.m3u8"},
		},
		AudioRelPath:     "hls/audio/index.m3u8",
		MasterRelPath:    "hls/master.m3u8",
		MezzanineRelPath: "mezzanine.mp4",
		PosterRelPath:    "poster.jpg",
	}

	rec := &putOrderRecorder{}
	runner := &TranscodeRunner{blobs: rec, mediaBucket: "test-media"}
	job := media.TranscodeJob{StoragePrefix: "clips/" + uuid.NewString() + "/"}

	total, err := runner.uploadResult(context.Background(), job, outputDir, result)
	require.NoError(t, err)
	require.Positive(t, total)

	require.NotEmpty(t, rec.keys)
	require.Equal(t, job.StoragePrefix+"hls/master.m3u8", rec.keys[len(rec.keys)-1],
		"master.m3u8 must be the very last object Put — a manifest pointing at segments that don't exist yet is worse than a stale one")
	for _, k := range rec.keys[:len(rec.keys)-1] {
		require.NotEqual(t, job.StoragePrefix+"hls/master.m3u8", k, "master must not be published more than once, and never early")
	}
}

// putOrderRecorder registra as chaves na ordem das chamadas a Put. Qualquer
// outro método causa um panic, porque a interface embutida é nula.
type putOrderRecorder struct {
	media.BlobStore
	mu   sync.Mutex
	keys []string
}

func (r *putOrderRecorder) Put(_ context.Context, _ string, key string, _ io.Reader, _ media.PutOptions) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, key)
	return nil
}
