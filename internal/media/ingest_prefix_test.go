package media_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/media"
	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/testutil"
)

// O worker precisa dar o mesmo resultado para os mesmos casos. Veja
// TestIngestPrefixFromSourceKey_SharedCases em cmd/worker.
func TestIngestPrefixFromSourceKey_SharedCases(t *testing.T) {
	t.Parallel()

	for _, tc := range testutil.IngestPrefixCases() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.Want, media.IngestPrefixFromSourceKey(tc.SourceKey))
		})
	}
}
