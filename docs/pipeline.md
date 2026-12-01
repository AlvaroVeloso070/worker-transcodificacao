# Etapa 4: pipeline de CI/CD

A pipeline usa o GitHub Actions e tem dois workflows:

| Workflow | Quando roda | O que faz |
| --- | --- | --- |
| [`ci.yml`](../.github/workflows/ci.yml) | Em todo push de branch e em todo PR para a `main` | Verifica o código, constrói a imagem e testa a aplicação completa. Na `main`, também publica a imagem |
| [`release.yml`](../.github/workflows/release.yml) | Quando uma tag de versão, como `2.0.0`, é enviada | Testa de novo a imagem já publicada e dá a ela o número da versão |

Um push novo não cancela a execução anterior, para que cada commit enviado possa
ter o próprio resultado. O GitHub cria uma execução **por push**: se um push tiver
vários commits, só o último é verificado. Para ter um resultado por commit, é
preciso enviar um de cada vez.

Um push numa branch com PR aberto gera duas execuções. A do push testa a branch,
e a do PR testa o resultado do merge com a `main`.

## CI

```mermaid
flowchart LR
    I([push ou PR]) --> L[Lint]
    I --> T[Testes]
    I --> M["golangci-lint (medição)<br/>não bloqueia"]
    I --> B[Build da imagem]
    T -->|cobertura| S["SonarQube Cloud<br/>só na main e em PRs"]
    B -->|imagem| E[Teste de ponta a ponta]
    L --> P["Publicação no GHCR<br/>só em push na main"]
    T --> P
    S --> P
    B --> P
    E --> P
```

| Job | O que executa | O que uma falha bloqueia |
| --- | --- | --- |
| **Lint** | `make lint` (`gofmt` e golangci-lint), `make sqlc-verificar` e `make vulnerabilidades` | A publicação |
| **Testes** | `make cobertura`: todos os testes, com detector de condições de corrida e o mesmo FFmpeg da imagem. Guarda o artefato `cobertura` | O Sonar e a publicação |
| **golangci-lint (medição)** | `make medicao`: complexidade e duplicação. Guarda o artefato `golangci-medicao` | Nada |
| **SonarQube Cloud** | Analisa o código com a cobertura do job Testes e espera o resultado do quality gate | A publicação |
| **Build da imagem** | Constrói a imagem `linux/amd64` e guarda o artefato `imagem` | O teste de ponta a ponta e a publicação |
| **Teste de ponta a ponta** | Sobe a aplicação com o Docker Compose, usando a imagem construída, e roda `scripts/e2e.sh`. Guarda o artefato `e2e-logs`, mesmo quando o teste falha | A publicação |
| **Publicação no GHCR** | Publica a imagem testada com a tag `sha-<commit>` e confere o digest. Guarda o artefato `imagem-publicada` | Uma release desse commit |

Uma falha só impede o **merge** de um PR se a proteção da `main` exigir o
resultado do job. Isso é configurado no GitHub, não nos workflows. A `main` exige
`Lint`, `Testes`, `Build da imagem`, `Teste de ponta a ponta` e
`SonarCloud Code Analysis`.

### Por que nesta ordem

- **Lint, Testes, medição e Build começam juntos**, porque não dependem um do
  outro. O resultado sai mais rápido, e uma falha no lint, por exemplo, não
  impede o teste de ponta a ponta.
- **O Sonar vem depois dos Testes** porque usa a cobertura gerada por eles. Assim,
  os testes não rodam duas vezes.
- **O teste de ponta a ponta vem depois do Build** porque usa a imagem que será
  publicada, e não uma construída só para o teste.
- **A publicação vem por último** e só acontece se todos os outros jobs passarem,
  exceto a medição. A medição serve para comparar o código antes e depois das
  refatorações, não para aprovar ou reprovar uma mudança.

**Dentro dos jobs**, a ordem dos comandos segue o que cada um precisa:

- **Lint:** `make lint` confere primeiro a formatação com o `gofmt` e, se ela
  estiver certa, roda o golangci-lint. Depois, `make sqlc-verificar` confere se o
  código gerado está atualizado, e `make vulnerabilidades` usa o govulncheck. Se um
  comando falhar, os seguintes não rodam. Esses comandos não dependem uns dos
  outros.
- **Testes:** o FFmpeg é instalado antes, porque os testes precisam dele.
- **Build:** o digest é lido depois que a imagem é criada.
- **Teste de ponta a ponta:** a imagem construída é carregada pelo digest antes de
  o Compose subir a aplicação. Só depois o fluxo é testado.
- **Publicação:** a imagem só é copiada para o GHCR depois que o digest dela é
  conferido com o do build. No fim, o digest publicado também é conferido.

O teste de ponta a ponta confere uma transcodificação completa, a volta do job à
fila depois de uma falha, a exclusão dos arquivos e o desligamento do worker sem
jobs em andamento.

## Release

```mermaid
flowchart LR
    I([tag de versão]) --> V[Verificar o commit e a imagem]
    V -->|digest| E[Teste de ponta a ponta]
    E --> P[Promover a imagem]
    P --> G[Criar a release no GitHub]
```

| Job | O que faz |
| --- | --- |
| **Release: verificar o commit e a imagem** | Confere se o commit está na `main` e se a imagem `sha-<commit>` existe, e obtém o digest dela |
| **Release: teste de ponta a ponta** | Baixa a imagem por esse digest e roda `scripts/e2e.sh` |
| **Release: promover a imagem** | Cria a tag da versão para a mesma imagem, sem outro build, e confere se o digest continua igual |
| **Release: criar a release no GitHub** | Cria a release com o endereço e o digest da imagem, e notas geradas pelo GitHub |

Cada job depende do anterior: se um falhar, os seguintes não rodam. As
verificações vêm primeiro porque são rápidas, e a release vem por último para só
ser criada depois que a imagem tiver o número da versão.

Para lançar uma versão, primeiro atualize `sonar.projectVersion`, no
[`sonar-project.properties`](../sonar-project.properties), por um PR. Esse
número também muda o que o Sonar conta como código novo, porque o projeto usa o
modo `previous_version`. Depois do merge, espere o CI do commit terminar na
`main` e envie a tag:

```bash
git switch main && git pull
git tag 2.0.0
git push origin 2.0.0
```

A tag precisa apontar para um commit cuja imagem foi publicada. Com um merge
commit, por exemplo, é ele que tem a imagem, e não os commits da branch. Se a tag
for enviada antes de o CI terminar, o primeiro job falha; depois que a imagem for
publicada, basta executar o workflow de novo.

A versão `1.0.0` foi criada antes da pipeline, e o `release.yml` ignora essa tag.

## Por que Continuous Delivery

Em **Continuous Delivery**, toda mudança aprovada fica pronta para ser lançada,
mas uma pessoa decide quando lançar. Em **Continuous Deployment**, ela vai para
produção sem essa decisão.

Usamos Continuous Delivery. Cada push na `main` que passa na pipeline publica uma
imagem testada, e lançar uma versão depende de uma tag criada à mão. Não há
deploy, porque o projeto não tem um servidor de produção. A aplicação é executada
com o Docker Compose, tanto na pipeline quanto no computador de quem for usá-la.

## Como garantimos que há um só build

O **digest** é um hash SHA-256 do manifesto da imagem. O manifesto contém os
hashes da configuração e das camadas, então qualquer mudança no conteúdo resulta
em outro digest. Cada execução do CI constrói a imagem uma vez, e o digest
acompanha essa imagem até a versão:

1. **Build:** salva a imagem num arquivo no formato OCI, que já inclui o
   manifesto, e registra o digest. A opção `--provenance=false` evita um índice em
   volta do manifesto, que teria outro digest.
2. **Teste de ponta a ponta:** copia esse arquivo para um registro temporário, com
   `skopeo copy --preserve-digests`. O Docker baixa a imagem **pelo digest** e
   recusa um conteúdo diferente. O Compose usa esse endereço, com
   `SEM_BUILD=1`, e o digest aparece em `containers.txt`, no artefato `e2e-logs`.
3. **Publicação:** confere se o digest do arquivo é o mesmo do build, copia o
   arquivo para o GHCR, também com `--preserve-digests`, e compara o digest
   publicado. O resultado fica no resumo da execução e no artefato
   `imagem-publicada`.
4. **Release:** testa a imagem por esse digest, copia o mesmo manifesto para a tag
   da versão e compara o digest de novo. Não usamos o
   `docker buildx imagetools create`, porque ele coloca um índice em volta do
   manifesto, e o digest muda.

Não usamos `docker save` e `docker load`, porque o Docker pode recriar o manifesto
ao importar e exportar a imagem.

Antes de publicar ou promover, os workflows verificam se a tag já existe no GHCR
e falham se ela apontar para outro digest. Por isso, se a imagem de um commit já
tiver sido publicada, executar **todos** os jobs de novo gera outra imagem, e a
publicação falha. Se só alguns jobs falharam, use **Re-run failed jobs**: se o
build tiver passado, a imagem é reaproveitada.

## Segurança

- Todas as actions são fixadas pelo SHA completo do commit, com a versão num
  comentário. As imagens do BuildKit e do registro temporário são fixadas pelo
  digest.
- Por padrão, os workflows só podem ler o repositório. Só a publicação e a
  promoção podem gravar no GHCR (`packages: write`), e só a criação da release
  pode gravar no repositório (`contents: write`).
- Os dois primeiros jobs da release podem ler os pacotes (`packages: read`). No
  teste, o login no GHCR é desfeito antes de a aplicação subir.
- O checkout não deixa o token salvo no repositório
  (`persist-credentials: false`).
- O `pull_request_target` não é usado, porque daria acesso a segredos em PRs de
  forks. O `SONAR_TOKEN` só é passado à etapa que envia a análise.
- Valores como o nome da tag chegam aos scripts por variáveis de ambiente, e não
  por `${{ }}` dentro do comando, para não serem executados como código.
- O teste de ponta a ponta cria um `.env` com credenciais aleatórias em cada
  execução. Elas só valem para aquele ambiente temporário, não são segredos do
  GitHub e não fazem parte do artefato `e2e-logs`.
- Todos os jobs têm um tempo limite.

## Limites conhecidos

- **Sonar:** o plano Free só analisa a `main` e PRs, então o job é pulado em pushes
  de outras branches. Ele também é pulado em PRs de forks, que não recebem o
  `SONAR_TOKEN`. Depois do merge, a análise da `main` ainda precisa passar para a
  imagem ser publicada.
- **Proteção da `main`:** o GitHub considera aprovado um job pulado, e o job do
  Sonar tem o mesmo nome nas execuções do push, em que é pulado, e do PR. Por isso,
  ele não é um bom check obrigatório. Por isso, a `main` exige o
  **SonarCloud Code Analysis**, que o aplicativo do SonarQube Cloud cria quando há
  uma análise. Um PR de fork não recebe esse check e, como ele é obrigatório, não
  pode ser aceito normalmente.
- **Plataforma:** a imagem é só para `linux/amd64`.
- **Builds repetidos:** construir o mesmo commit de novo pode gerar outro digest.
  Por isso, reaproveitamos a imagem em vez de reconstruí-la.
- **Tags no GHCR:** quem tem permissão de escrita no pacote ainda pode mudar uma
  tag fora da pipeline. O digest identifica a imagem com segurança.
- **Tempo de guarda:** o artefato `imagem` fica disponível por 7 dias. Depois
  disso, não dá para repetir só o teste de ponta a ponta ou a publicação; a imagem
  publicada no GHCR não é afetada.
- **Serviços externos:** a pipeline depende do GitHub, do SonarQube Cloud e dos
  serviços de onde vêm as imagens, os módulos Go e os dados de vulnerabilidades. A
  versão do `ubuntu-latest` e as ferramentas que ele inclui, como Docker e skopeo,
  são atualizadas pelo GitHub.
- **Novas vulnerabilidades:** a lista consultada pelo govulncheck é atualizada com
  o tempo. Um commit que já passou pode falhar numa nova execução, sem nenhuma
  mudança no código.
