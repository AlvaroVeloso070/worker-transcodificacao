package media_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
)

func TestIngestPrefixFromSourceKey(t *testing.T) {
	sessionID := "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
	require.Equal(t, "ingest/"+sessionID+"/", media.IngestPrefixFromSourceKey("ingest/"+sessionID+"/source.mp4"))
	require.Equal(t, "ingest/"+sessionID+"/", media.IngestPrefixFromSourceKey("ingest/"+sessionID+"/source.mkv"))
	require.Empty(t, media.IngestPrefixFromSourceKey(""))
	require.Empty(t, media.IngestPrefixFromSourceKey("source.mp4"))
	require.Empty(t, media.IngestPrefixFromSourceKey("ingest/source.mp4"), "never delete the whole ingest/ prefix")
	require.Empty(t, media.IngestPrefixFromSourceKey("clips/x/poster.jpg"))
}

// Um resultado vazio significa que nada pode ser apagado.
func TestIngestPrefixFromSourceKey_EdgeCases(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		sourceKey string
		want      string
	}{
		{"source in its own directory", "ingest/x/source.mp4", "ingest/x/"},
		{"nested directories", "ingest/x/y/source.mp4", "ingest/x/y/"},
		{"directory only", "ingest/x/", "ingest/x/"},
		{"directory with a space", "ingest/ /source.mp4", "ingest/ /"},

		{"empty", "", ""},
		{"slash only", "/", ""},
		{"dot", ".", ""},
		{"dot dot", "..", ""},
		{"no directory", "source.mp4", ""},
		{"ingest itself", "ingest", ""},
		{"ingest with a trailing slash", "ingest/", ""},
		{"file directly in ingest", "ingest/source.mp4", ""},

		{"double slash after ingest", "ingest//source.mp4", ""},
		{"double slashes around the id", "ingest//x//source.mp4", "ingest/x/"},
		{"trailing double slash", "ingest//", ""},
		{"leading slash", "/ingest/x/source.mp4", ""},
		{"leading double slash", "//ingest/x/source.mp4", ""},

		{"dot after ingest", "ingest/./source.mp4", ""},
		{"dot dot back to ingest", "ingest/x/../source.mp4", ""},
		{"dot dot out of ingest", "ingest/../source.mp4", ""},
		{"dot dot into another prefix", "ingest/../clips/x/source.mp4", ""},
		{"dot dot to the bucket root", "ingest/x/../../source.mp4", ""},
		{"dot dot beyond the bucket root", "ingest/../../source.mp4", ""},
		{"dot dot back to another id", "ingest/x/../y/source.mp4", "ingest/y/"},
		{"dot dot at the end", "ingest/x/..", "ingest/x/"},
		{"leading dot dot", "../ingest/x/source.mp4", ""},
		{"leading dot", "./ingest/x/source.mp4", "ingest/x/"},

		{"another prefix", "clips/x/poster.jpg", ""},
		{"prefix that starts with ingest", "ingestao/x/source.mp4", ""},
		{"uppercase prefix", "INGEST/x/source.mp4", ""},
		{"ingest in the middle", "clips/ingest/x/source.mp4", ""},

		// A barra invertida é um caractere comum, e não um separador.
		{"only backslashes", `ingest\x\source.mp4`, ""},
		{"backslash instead of the second slash", `ingest/x\source.mp4`, ""},
		{"backslash in the id", `ingest/x\y/source.mp4`, `ingest/x\y/`},
		{"backslash dot dot", `ingest/x\..\source.mp4`, ""},
		{"drive letter", `C:\ingest\x\source.mp4`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, media.IngestPrefixFromSourceKey(tc.sourceKey))
		})
	}
}
