package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
)

// fakeBlobStore simula o storage para fetchUserPoster. Só Stat e Get são
// usados; qualquer outro método causa um panic, para que uma chamada
// inesperada apareça no teste.
type fakeBlobStore struct {
	statErr    error
	getBody    []byte
	getErr     error
	statCalled bool
	getCalled  bool
}

func (f *fakeBlobStore) Put(context.Context, string, string, io.Reader, media.PutOptions) error {
	panic("Put not expected in this test")
}

func (f *fakeBlobStore) Get(context.Context, string, string) (io.ReadCloser, error) {
	f.getCalled = true
	if f.getErr != nil {
		return nil, f.getErr
	}
	return io.NopCloser(bytes.NewReader(f.getBody)), nil
}

func (f *fakeBlobStore) Stat(context.Context, string, string) (media.ObjectInfo, error) {
	f.statCalled = true
	if f.statErr != nil {
		return media.ObjectInfo{}, f.statErr
	}
	return media.ObjectInfo{Size: int64(len(f.getBody))}, nil
}

func (f *fakeBlobStore) List(context.Context, string, string) ([]media.ObjectInfo, error) {
	panic("List not expected in this test")
}

func (f *fakeBlobStore) DeletePrefix(context.Context, string, string) error {
	panic("DeletePrefix not expected in this test")
}

func (f *fakeBlobStore) PublicURL(string, string) string {
	panic("PublicURL not expected in this test")
}

func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Com a capa no storage, ela é baixada para scratchDir/user-poster.jpg.
func TestFetchUserPoster_Present_DownloadsToScratch(t *testing.T) {
	t.Parallel()

	sessionID := uuid.NewString()
	blobs := &fakeBlobStore{getBody: []byte("fake jpeg bytes")}
	r := &TranscodeRunner{blobs: blobs, ingestBucket: "ingest-bucket"}
	job := media.TranscodeJob{SourceKey: "ingest/" + sessionID + "/source.mp4"}
	scratchDir := t.TempDir()

	got := r.fetchUserPoster(context.Background(), job, scratchDir, discardLog())

	require.True(t, blobs.statCalled, "must HEAD-check before downloading")
	require.True(t, blobs.getCalled)
	require.Equal(t, filepath.Join(scratchDir, "user-poster.jpg"), got)
	gotBytes, err := os.ReadFile(got)
	require.NoError(t, err)
	require.Equal(t, []byte("fake jpeg bytes"), gotBytes)
}

// Sem capa, o caso mais comum, devolve "" sem tentar o download, e a capa é
// extraída do vídeo.
func TestFetchUserPoster_Absent_ReturnsEmpty(t *testing.T) {
	t.Parallel()

	sessionID := uuid.NewString()
	blobs := &fakeBlobStore{statErr: media.ErrObjectNotFound}
	r := &TranscodeRunner{blobs: blobs, ingestBucket: "ingest-bucket"}
	job := media.TranscodeJob{SourceKey: "ingest/" + sessionID + "/source.mp4"}

	got := r.fetchUserPoster(context.Background(), job, t.TempDir(), discardLog())

	require.Empty(t, got)
	require.False(t, blobs.getCalled, "no GET without a successful HEAD")
}

// Um erro inesperado no Stat não pode fazer o job falhar.
func TestFetchUserPoster_StatErrors_ReturnsEmpty(t *testing.T) {
	t.Parallel()

	sessionID := uuid.NewString()
	blobs := &fakeBlobStore{statErr: errors.New("storage backend unreachable")}
	r := &TranscodeRunner{blobs: blobs, ingestBucket: "ingest-bucket"}
	job := media.TranscodeJob{SourceKey: "ingest/" + sessionID + "/source.mp4"}

	got := r.fetchUserPoster(context.Background(), job, t.TempDir(), discardLog())

	require.Empty(t, got)
	require.False(t, blobs.getCalled)
}

// O mesmo vale quando o Stat funciona, mas o Get falha.
func TestFetchUserPoster_GetErrors_ReturnsEmpty(t *testing.T) {
	t.Parallel()

	sessionID := uuid.NewString()
	blobs := &fakeBlobStore{getErr: errors.New("get failed")}
	r := &TranscodeRunner{blobs: blobs, ingestBucket: "ingest-bucket"}
	job := media.TranscodeJob{SourceKey: "ingest/" + sessionID + "/source.mp4"}

	got := r.fetchUserPoster(context.Background(), job, t.TempDir(), discardLog())

	require.Empty(t, got)
}

// Uma chave fora do formato ingest/{id}/ não pode gerar nenhuma chamada ao
// storage. Se gerasse, o fakeBlobStore causaria um panic.
func TestFetchUserPoster_MalformedSourceKey_NeverCallsBlobStore(t *testing.T) {
	t.Parallel()

	blobs := &fakeBlobStore{}
	r := &TranscodeRunner{blobs: blobs, ingestBucket: "ingest-bucket"}
	job := media.TranscodeJob{SourceKey: "source.mp4"}

	got := r.fetchUserPoster(context.Background(), job, t.TempDir(), discardLog())

	require.Empty(t, got)
	require.False(t, blobs.statCalled)
	require.False(t, blobs.getCalled)
}
