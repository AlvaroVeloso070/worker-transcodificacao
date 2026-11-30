package testutil

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/AlvaroVeloso070/worker-transcodificacao/internal/platform/storage/s3compat"
)

// NewStorage inicia um container do RustFS e devolve um cliente e um bucket
// já criado. O container é removido no fim do teste. Como não há um módulo
// do testcontainers para o RustFS, a imagem é usada diretamente.
func NewStorage(t *testing.T) (*s3compat.Client, string) {
	t.Helper()

	if testing.Short() {
		t.Skip("teste de integração ignorado com -short")
	}

	ctx := context.Background()
	req := testcontainers.ContainerRequest{
		Image:        "rustfs/rustfs@sha256:e620d37756fff072b10bf648c7bb9d370d7e91a928b7e6a5e1ac85bdfb4e4dab",
		ExposedPorts: []string{"9000/tcp"},
		Env: map[string]string{
			"RUSTFS_ADDRESS":    ":9000",
			"RUSTFS_ACCESS_KEY": "rustfsadmin",
			"RUSTFS_SECRET_KEY": "rustfsadmin",
			"RUSTFS_VOLUMES":    "/data",
		},
		WaitingFor: wait.ForListeningPort("9000/tcp").WithStartupTimeout(60 * time.Second),
	}
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	require.NoError(t, err, "start rustfs container")
	t.Cleanup(func() {
		require.NoError(t, container.Terminate(context.Background()))
	})

	host, err := container.Host(ctx)
	require.NoError(t, err)
	port, err := container.MappedPort(ctx, "9000")
	require.NoError(t, err)

	endpoint := fmt.Sprintf("http://%s:%s", host, port.Port())
	client := s3compat.NewClient(s3compat.Config{
		Endpoint:        endpoint,
		AccessKeyID:     "rustfsadmin",
		SecretAccessKey: "rustfsadmin",
		Region:          "us-east-1",
		PathStyle:       true,
		PublicBaseURL:   endpoint,
	})

	bucket := "test-" + uuid.NewString()[:8]
	// A porta abre antes de o RustFS aceitar requisições S3, então a criação do
	// bucket é repetida por algum tempo, em vez de usar uma espera fixa.
	require.Eventually(t, func() bool {
		return client.CreateBucketIfNotExists(ctx, bucket) == nil
	}, 30*time.Second, 500*time.Millisecond, "create test bucket")

	return client, bucket
}
