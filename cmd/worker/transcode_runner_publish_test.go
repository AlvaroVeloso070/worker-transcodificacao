// Testes da publicação dos arquivos no storage: ordem, metadados e erros.
package main

import (
	"context"
	"errors"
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

// Cada arquivo vai para o bucket de mídia com o tipo dele e a mesma política
// de cache, e o total soma o tamanho de todos.
func TestUploadResult_SendsEveryFileInOrderWithItsMetadata(t *testing.T) {
	outputDir, result := writeEncodedFiles(t)
	rec := &uploadRecorder{}

	total, err := uploadTo(rec, outputDir, result)

	require.NoError(t, err)
	object := func(relPath, contentType string) uploadedObject {
		return uploadedObject{
			bucket: harnessMediaBucket,
			key:    "clips/x/" + relPath,
			body:   "conteúdo de " + relPath,
			opts: media.PutOptions{
				ContentType:  contentType,
				CacheControl: "public, max-age=31536000, immutable",
			},
		}
	}
	want := []uploadedObject{
		object("mezzanine.mp4", "video/mp4"),
		object("poster.jpg", "image/jpeg"),
		object("hls/720p30/init.mp4", "video/mp4"),
		object("hls/720p30/seg-00000.m4s", "video/iso.segment"),
		object("hls/audio/init.mp4", "video/mp4"),
		object("hls/audio/seg-00000.m4s", "video/iso.segment"),
		object("hls/720p30/index.m3u8", "application/vnd.apple.mpegurl"),
		object("hls/audio/index.m3u8", "application/vnd.apple.mpegurl"),
		object("hls/master.m3u8", "application/vnd.apple.mpegurl"),
	}
	require.Equal(t, want, rec.objects)

	var wantTotal int64
	for _, o := range want {
		wantTotal += int64(len(o.body))
	}
	require.Equal(t, wantTotal, total)
}

// O primeiro erro interrompe a publicação, e o que já foi enviado fica no
// storage. A leitura de cada pasta só acontece na vez dela, depois do envio
// das anteriores.
func TestUploadResult_StopsAtTheFirstError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, outputDir string, rec *uploadRecorder)
		// wantErr recebe outputDir, que aparece nos erros do sistema de arquivos.
		wantErr  func(outputDir string) string
		uploaded []string
	}{
		{
			name: "missing file",
			arrange: func(t *testing.T, outputDir string, _ *uploadRecorder) {
				require.NoError(t, os.Remove(filepath.Join(outputDir, "poster.jpg")))
			},
			wantErr: func(outputDir string) string {
				return "stat poster.jpg: stat " + outputDir + "/poster.jpg: no such file or directory"
			},
			uploaded: []string{"mezzanine.mp4"},
		},
		{
			name: "missing directory",
			arrange: func(t *testing.T, outputDir string, _ *uploadRecorder) {
				require.NoError(t, os.RemoveAll(filepath.Join(outputDir, "hls/audio")))
			},
			wantErr: func(outputDir string) string {
				return "read variant dir hls/audio: open " + outputDir + "/hls/audio: no such file or directory"
			},
			uploaded: []string{
				"mezzanine.mp4", "poster.jpg",
				"hls/720p30/init.mp4", "hls/720p30/seg-00000.m4s",
			},
		},
		{
			name: "storage error",
			arrange: func(_ *testing.T, _ string, rec *uploadRecorder) {
				rec.failKey = "clips/x/hls/audio/index.m3u8"
			},
			wantErr: func(string) string {
				return "upload hls/audio/index.m3u8: storage unavailable"
			},
			uploaded: []string{
				"mezzanine.mp4", "poster.jpg",
				"hls/720p30/init.mp4", "hls/720p30/seg-00000.m4s",
				"hls/audio/init.mp4", "hls/audio/seg-00000.m4s",
				"hls/720p30/index.m3u8",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outputDir, result := writeEncodedFiles(t)
			rec := &uploadRecorder{}
			tc.arrange(t, outputDir, rec)

			total, err := uploadTo(rec, outputDir, result)

			require.EqualError(t, err, tc.wantErr(outputDir))
			require.Zero(t, total)
			var want []string
			for _, relPath := range tc.uploaded {
				want = append(want, "clips/x/"+relPath)
			}
			var got []string
			for _, o := range rec.objects {
				got = append(got, o.key)
			}
			require.Equal(t, want, got)
		})
	}
}

// uploadTo publica em store os arquivos de outputDir, no prefixo clips/x/.
func uploadTo(store media.BlobStore, outputDir string, result transcode.Result) (int64, error) {
	runner := &TranscodeRunner{blobs: store, mediaBucket: harnessMediaBucket}
	job := media.TranscodeJob{StoragePrefix: "clips/x/"}
	return runner.uploadResult(context.Background(), job, outputDir, result)
}

// writeEncodedFiles cria os arquivos de uma codificação com uma qualidade e
// o grupo de áudio, cada um com um conteúdo diferente.
func writeEncodedFiles(t *testing.T) (outputDir string, result transcode.Result) {
	t.Helper()
	outputDir = t.TempDir()
	for _, relPath := range []string{
		"mezzanine.mp4", "poster.jpg", "hls/master.m3u8",
		"hls/720p30/init.mp4", "hls/720p30/seg-00000.m4s", "hls/720p30/index.m3u8",
		"hls/audio/init.mp4", "hls/audio/seg-00000.m4s", "hls/audio/index.m3u8",
	} {
		path := filepath.Join(outputDir, relPath)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("conteúdo de "+relPath), 0o644))
	}
	return outputDir, transcode.Result{
		Renditions:       []transcode.RenditionOutput{{Name: "720p30", PlaylistRelPath: "hls/720p30/index.m3u8"}},
		AudioRelPath:     "hls/audio/index.m3u8",
		MasterRelPath:    "hls/master.m3u8",
		MezzanineRelPath: "mezzanine.mp4",
		PosterRelPath:    "poster.jpg",
	}
}

type uploadedObject struct {
	bucket, key, body string
	opts              media.PutOptions
}

// uploadRecorder registra tudo o que cada Put recebe, na ordem. O Put de
// failKey falha e não é registrado. Qualquer outro método causa um panic.
type uploadRecorder struct {
	media.BlobStore
	failKey string
	objects []uploadedObject
}

func (r *uploadRecorder) Put(_ context.Context, bucket, key string, body io.Reader, opts media.PutOptions) error {
	if key == r.failKey {
		return errors.New("storage unavailable")
	}
	content, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	r.objects = append(r.objects, uploadedObject{bucket, key, string(content), opts})
	return nil
}
