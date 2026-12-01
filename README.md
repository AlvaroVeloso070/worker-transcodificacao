# Worker de transcodificação

Serviço em Go que converte vídeos para streaming. Ele pega jobs de uma fila no
PostgreSQL, baixa o vídeo original de um storage compatível com S3, gera as
versões HLS com o FFmpeg e publica o resultado.

Projeto final da disciplina **Implantação e Entrega de Software** (2026/2),
Engenharia de Software, Instituto de Informática da UFG. Professora: Sofia Costa
Paiva.

**O [relatório](docs/relatorio.md) mostra as 8 etapas do trabalho e as
evidências.**

O código foi extraído de um projeto maior, o ClipVault. Veja em
[docs/origem.md](docs/origem.md) o que foi aproveitado, removido e criado.

## Como funciona

```mermaid
flowchart LR
    CLI[clipctl] -->|1. envia o original| S3[(Storage S3)]
    CLI -->|2. cria o job| PG[(PostgreSQL)]
    PG -->|3. NOTIFY ou consulta a cada 15 s| W[worker]
    S3 -->|4. baixa o original| W
    W -->|5. ffprobe e ffmpeg| W
    W -->|6. publica HLS, mezanino e capa| S3
    W -->|7. conclui o job| PG
```

| Recurso | Como é feito |
| --- | --- |
| Vários workers sem repetir jobs | `FOR UPDATE SKIP LOCKED` e um índice único que permite só um job ativo por clipe |
| Queda do worker | Cada job tem um *lease* de 30 min, renovado a cada 60 s; o *reaper* recupera os vencidos |
| Falhas | Até 3 tentativas, com espera maior a cada uma |
| Desligamento (SIGTERM) | O worker para de pegar jobs; o que estiver em andamento tem um prazo para terminar e, se passar dele, volta para a fila sem contar como tentativa |
| Publicação | O worker confirma que o job ainda é dele antes de limpar o destino e interrompe a publicação se perceber que o perdeu. A playlist principal vai por último, depois dos arquivos que ela usa. Ainda há [limites](docs/leitura-de-codigo.md#situação-na-versão-200) |
| Exclusão de arquivos | Uma fila própria, que repete as falhas comuns sem limite. A exclusão só para de vez no terceiro *lease* vencido |
| Operação | Métricas do Prometheus em `/metrics`, healthcheck e logs em JSON |

Cada vídeo gera até três qualidades (1080p, 720p e 480p), sem passar da
resolução nem do fps do original.

## Como executar

Você precisa do Docker com o Compose e do Make.

```bash
make up
docker compose ps
```

Na primeira vez, o `make up` cria o `.env`, com credenciais aleatórias para o
banco e o storage locais. Todos os comandos `docker compose` precisam desse
arquivo. Para usá-los num clone novo, sem o `make up`, execute antes:

```bash
./scripts/preparar-env.sh
```

O `.env` fica fora do Git e da imagem, e o script nunca altera um que já exista.
Se ele existir, mas faltar alguma variável, o script mostra quais são
necessárias. O `docker compose config` mostra as credenciais, então não publique
a saída dele.

Se preciso, repita o `docker compose ps` até o `worker` aparecer como `healthy`.
Depois, envie um vídeo MP4, MOV ou MKV. Este
exemplo usa um dos vídeos de teste do repositório:

```bash
docker compose run --rm \
  -v "$PWD/internal/platform/transcode/testdata:/entrada:ro,z" \
  clipctl enqueue --file /entrada/sample.mp4 --duration 5
```

O comando mostra o `clipId`. Para acompanhar o processamento ou apagar o clipe,
use esse valor no lugar de `ID`. Em `status`, `"Status":"ready"` indica que o
vídeo está pronto.

```bash
docker compose run --rm clipctl status --clip ID
docker compose run --rm clipctl delete --clip ID
```

O `delete` não mostra nada quando dá certo, e os arquivos são apagados em segundo
plano. O worker consulta a fila de exclusão a cada minuto. **Depois da exclusão, o
`status` ainda mostra `ready`**, então não serve para confirmá-la.

O worker roda sem root (UID 65532), então esse usuário precisa conseguir ler o
vídeo. As métricas ficam em <http://localhost:9090/metrics>. Use `make logs`
para ver os logs e `make down` para parar o ambiente. O próximo `make up` começa
com um ambiente vazio: os volumes antigos continuam no disco, mas não são usados.

### Se a senha do banco não for aceita

Isso acontece quando o `.env` é novo, mas os containers são antigos: de antes de
ele existir ou de um `.env` perdido. O PostgreSQL guarda a senha com que foi
criado. Por isso, o `make up` para no serviço `migrate`, e
`docker compose logs migrate` mostra `password authentication failed`. O RustFS
usa as chaves novas sem perder os arquivos. Nada é apagado. Se você ainda tiver o
`.env` antigo, coloque-o de volta e execute `make up`. Se não:

- **Para manter os dados**, não execute `make down`. Depois que o `make up`
  falhar, troque a senha do banco pela do `.env` e tente de novo:

  ```bash
  docker compose exec -T postgres sh -c \
    'psql -U worker -v senha="$POSTGRES_PASSWORD"' <<< "ALTER USER worker PASSWORD :'senha'"
  make up
  ```

- **Para começar com um ambiente vazio**, execute `make down` e depois `make up`.
  Os volumes antigos continuam no disco, mas o ambiente novo não os usa.

## Testes e verificações

| Comando | O que faz | Precisa de |
| --- | --- | --- |
| `make test-rapido` | Testes que não usam serviços externos | Go |
| `make test` | Todos os testes, com detector de condições de corrida | Go, compilador C, Docker, FFmpeg com `libx264` |
| `make cobertura` | Todos os testes, com a cobertura em `coverage.out` | Go, compilador C, Docker, FFmpeg com `libx264` |
| `make e2e` | Sobe o ambiente e testa o fluxo completo | Docker, `curl` |
| `make lint` | `gofmt` e golangci-lint | Go |
| `make vulnerabilidades` | Vulnerabilidades conhecidas (govulncheck) | Go |
| `make sqlc-verificar` | Se o código gerado está atualizado | Go |

O Make usa a versão do Go indicada no `go.mod`. Os testes de integração usam
PostgreSQL, RustFS e FFmpeg reais. Os testes de AV1 só rodam se o FFmpeg tiver o
`libsvtav1`. `make ajuda` lista todos os comandos.

> O `make e2e` recria o ambiente do zero e **apaga os dados locais deste projeto**
> antes e depois do teste.

## Pipeline

A pipeline usa o GitHub Actions. Em todo push de branch e em todo PR para a
`main`, ela verifica o código, constrói a imagem e testa a aplicação completa com
o Docker Compose. Na `main`, se tudo passar, a imagem testada é publicada no
GHCR. Uma tag de versão, criada à mão, testa de novo essa mesma imagem e a
promove, sem outro build.

Veja em [docs/pipeline.md](docs/pipeline.md) cada etapa e o motivo das escolhas.

## Organização

| Caminho | Conteúdo |
| --- | --- |
| `cmd/worker` | Worker: execução dos jobs, métricas e desligamento |
| `cmd/clipctl` | Linha de comando: criar os buckets e enviar, consultar ou apagar clipes |
| `cmd/migrate` | Migrations do banco |
| `internal/media` | Domínio: filas, regras de nova tentativa e qualidades |
| `internal/platform` | FFmpeg, storage S3, configuração, métricas e acesso ao banco |
| `internal/testutil` | Containers e dados dos testes de integração |
| `db` | Migrations e consultas do sqlc |
| `scripts` | Criação do `.env`, teste de ponta a ponta, coleta das medições e geração dos vídeos de teste |
| `docs` | Documentação do trabalho: [relatório](docs/relatorio.md), [origem do código](docs/origem.md), [leitura](docs/leitura-de-codigo.md), [análise estática](docs/analise-estatica.md) e [pipeline](docs/pipeline.md), além dos dados das medições |

## Configuração

Para uso local, o `compose.yaml` já define tudo, com as credenciais do `.env`.
Para executar fora dele, estas variáveis são obrigatórias:

| Variável | Descrição |
| --- | --- |
| `WORKER_ENV` | Nome do ambiente, mostrado no log |
| `WORKER_DATABASE_URL` | Conexão com o PostgreSQL |
| `WORKER_STORAGE_ENDPOINT` | Endereço do storage S3 |
| `WORKER_STORAGE_ACCESS_KEY_ID` | Chave de acesso ao storage |
| `WORKER_STORAGE_SECRET_ACCESS_KEY` | Chave secreta do storage |
| `WORKER_STORAGE_INGEST_BUCKET` | Bucket dos vídeos originais |
| `WORKER_STORAGE_MEDIA_BUCKET` | Bucket dos arquivos publicados |
| `WORKER_MEDIA_PUBLIC_BASE_URL` | Endereço público do bucket de mídia |

As mais usadas entre as opcionais:

| Variável | Padrão | Descrição |
| --- | --- | --- |
| `WORKER_TRANSCODE_CONCURRENCY` | `2` | Jobs simultâneos por worker |
| `WORKER_TRANSCODE_VIDEO_CODEC` | `h264` | `h264` ou `av1` |
| `WORKER_TRANSCODE_MIN_FREE_BYTES` | 2 GiB | Espaço livre mínimo para pegar um job |
| `WORKER_SHUTDOWN_DRAIN_TIMEOUT` | `10m` | Prazo para o job em andamento terminar no desligamento |

As demais, como bitrates, pool de conexões e caminhos do FFmpeg, estão em
[`internal/platform/config/config.go`](internal/platform/config/config.go).

## Licença

O código está sob a [licença MIT](LICENSE). A imagem Docker inclui o FFmpeg, que
usa a GPLv3; veja [AVISOS-DE-TERCEIROS.md](AVISOS-DE-TERCEIROS.md).
