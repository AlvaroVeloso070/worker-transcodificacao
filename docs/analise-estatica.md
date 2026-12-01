# Etapa 3: análise estática inicial

Este é o registro da etapa 3, feito antes das refatorações. Os resultados finais
estão no [relatório](relatorio.md#etapa-7-comparação).


## Versão analisada

A medição foi feita em 30/11/2026, no commit
[`d33dc68`](https://github.com/AlvaroVeloso070/worker-transcodificacao/commit/d33dc680eb233b8fff5b554407335020923ca71b)
da `main`, na [execução 46481111898](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46481111898).
Em relação à tag `1.0.0`, só mudaram os arquivos da análise, o `Makefile` e o
`.gitignore`. Este comando não mostra nada, o que confirma que o código Go, o
SQL e as dependências são iguais:

```bash
git diff 1.0.0 d33dc68 -- '*.go' '*.sql' go.mod go.sum
```

## Ferramentas

| Ferramenta | Para que foi usada |
| --- | --- |
| [SonarQube Cloud](https://sonarcloud.io/project/overview?id=AlvaroVeloso070_worker-transcodificacao), perfil e gate padrão | *Code smells*, dívida em tempo, bugs, vulnerabilidades, duplicação e cobertura |
| golangci-lint 2.12.2, com a [`.golangci-medicao.yml`](../.golangci-medicao.yml) | Complexidade, tamanho de função, aninhamento, duplicação e número de parâmetros |

O Sonar analisa o repositório inteiro, inclusive Dockerfile, Compose, SQL e
scripts. Do código principal, só ficam de fora testes, dados de teste, código
gerado, documentação e arquivos criados pela medição.

## Resultados

### SonarQube Cloud

| Medida | Valor |
| --- | ---: |
| *Code smells* | 28 |
| Dívida técnica estimada | 113 min |
| Dívida em relação ao custo de desenvolvimento estimado | 0,1% |
| Nota de manutenibilidade | A |
| Bugs (nota de confiabilidade) | 0 (A) |
| Vulnerabilidades (nota de segurança) | 2 (E) |
| *Security hotspots* | 0 |
| Duplicação | 0,0% |
| Cobertura | 75,5% |
| Complexidade cognitiva total | 408 |
| Complexidade ciclomática total | 569 |
| Linhas de código analisadas | 3.607 |

![Resumo do SonarQube Cloud para o commit d33dc680: gate aprovado, 2 itens de segurança (E), 28 de confiabilidade (A), 19 de manutenibilidade (A), 75,5% de cobertura e 0,0% de duplicação](evidencias/1.0.0/prints/sonar-resumo.png)

#### Por que a tela mostra números diferentes

São os **mesmos 30 achados**, contados de duas formas:

| Regra | Achados | Na tabela (tipo) | Na tela (qualidade afetada) |
| --- | ---: | --- | --- |
| `go:S8239` | 19 | *Code smell* | Confiabilidade **e** manutenibilidade |
| `shell:S7688` | 9 | *Code smell* | Confiabilidade |
| `secrets:S6698` e `go:S5332` | 2 | Vulnerabilidade | Segurança |

Na tela, um achado pode contar em mais de uma qualidade. Por isso, ela mostra 28
itens de confiabilidade e 19 de manutenibilidade, embora nenhum seja do tipo bug.
Os 2h53 (173 min) da lista somam os 113 min dos *code smells* e os 60 min das
vulnerabilidades. A comparação final usa os tipos, como na tabela acima.

![Lista de achados no SonarQube Cloud: 30 achados e 2h53 de esforço, começando pela senha do PostgreSQL no compose.yaml](evidencias/1.0.0/prints/sonar-achados.png)

O **aviso da análise** na tela é sobre SQL. O Sonar trata os arquivos `.sql` como
PL/SQL (Oracle), e quatro regras (`S3618`, `S3641`, `S3651` e `S3921`) precisam de
uma configuração extra para funcionar. Elas não se aplicam ao PostgreSQL, e a
configuração será a mesma em todas as medições.

### golangci-lint

| Verificação | Limite | Achados |
| --- | ---: | ---: |
| Complexidade cognitiva (`gocognit`) | 15 | 9 |
| Tamanho da função (`funlen`) | 80 linhas ou 50 instruções | 3 |
| Complexidade ciclomática (`gocyclo`) | 15 | 1 |
| Número de parâmetros (`revive`) | 7 | 1 |
| Duplicação (`dupl`) | 100 *tokens* | 0 |
| Aninhamento (`nestif`) | 5 | 0 |
| **Total** | | **14** |

| Função | O que passou do limite |
| --- | --- |
| `processJob` | Complexidade cognitiva 27, ciclomática 24 e 94 instruções |
| `uploadResult` | Complexidade cognitiva 24 |
| `ReapExpiredMediaDeletionLeases` | Complexidade cognitiva 22 |
| `listen` | Complexidade cognitiva 21 |
| `run` (`clipctl`) | Complexidade cognitiva 19 |
| `ClaimTranscodeJob` e `ReapExpiredTranscodeLeases` | Complexidade cognitiva 18 em cada uma |
| `Load` (configuração) | Complexidade cognitiva 16 e 88 linhas |
| `claimLoop` | Complexidade cognitiva 16 |
| `run` (worker) | 56 instruções |
| `NewTranscodeRunner` | 12 parâmetros |

### Correção na medição do golangci-lint

A primeira execução mostrou **11** achados, mas o correto são **14**. Por padrão,
o golangci-lint mostra só um achado por linha. Assim, o `processJob` aparecia
apenas na complexidade cognitiva, sem a ciclomática e as 94 instruções, e o
tamanho de `Load` também ficava escondido.

Depois desse resultado, adicionamos `uniq-by-line: false`. **Nenhum limite
mudou.** A correção revela mais problemas na versão inicial e evita que um achado
antes escondido pareça novo depois de uma refatoração. A medição corrigida foi
feita localmente, com a mesma versão da ferramenta e código Go idêntico ao da
`1.0.0`. Os dois resultados foram guardados.

## Análise dos achados do Sonar

| Regra | Qtde. | Onde | Avaliação |
| --- | ---: | --- | --- |
| `go:S8239`: usar o contexto recebido em vez de criar outro | 19 | `transcode_runner.go` | Depende do caso; veja abaixo |
| `shell:S7688`: usar `[[ ]]` em vez de `[ ]` | 9 | `scripts/e2e.sh` | Simples de corrigir |
| `secrets:S6698`: senha do PostgreSQL no código | 1 | `compose.yaml` | A senha só serve para o ambiente local, mas dá para tirá-la do arquivo |
| `go:S5332`: uso de HTTP | 1 | `cmd/worker/main.go` | Falso positivo: com a configuração padrão, o healthcheck só acessa o próprio container (`localhost`) |

A nota E em segurança vem da senha no `compose.yaml`, que o Sonar considera um
problema da maior gravidade.

### Por que não trocar todos os contextos

Seguir a regra `go:S8239` em todos os casos **criaria bugs**. O `ctx` é cancelado
quando o worker recebe o SIGTERM, e é justamente depois disso que ele ainda
precisa terminar o job ou devolvê-lo à fila. Com o `ctx` já cancelado, essas
operações falhariam.

Em dois dos 19 casos, a limpeza do destino (linha 317) e a publicação (linha
321), o alerta aponta um problema real, o achado **L2** da leitura. A correção
certa é usar o contexto do job (`jobCtx`), e não o `ctx` sugerido.

Por isso, **diminuir esse número não é uma meta**. Ele pode cair quando código
repetido for reunido, e o relatório vai separar essa queda das correções. Nenhum
achado será marcado como falso positivo ou descartado no Sonar.

## Leitura e ferramentas se completam

Os achados L1 a L12 estão no [registro da leitura](leitura-de-codigo.md), feito
na etapa 2.

| Achado da leitura | Sonar | golangci-lint |
| --- | --- | --- |
| L1: falha registrada sem conferir o dono do job | Não | Não |
| L2: publicação continua depois de perder o job | Indiretamente (`S8239`) | Não |
| L3: um contador com dois significados | Não | Não |
| L4 a L6: job parado, erros ignorados e métricas incompletas | Não | Não |
| L7: `processJob` longo e com várias responsabilidades | Não | **Sim**, em 3 medidas |
| L8 a L11: código e valores repetidos | Não | Não |
| L12: parâmetros demais | Não | **Sim** |

- **Só a leitura encontrou** a maior parte dos problemas de confiabilidade
  registrados nela (L1 a L6) e as repetições L8 a L11. O Sonar mediu 0,0% de duplicação, e o `dupl` não apontou nada: os
  trechos repetidos são pequenos demais para os limites das duas ferramentas.
- **Só as ferramentas encontraram** a complexidade de funções fora do foco da
  leitura, como `listen` e `Load`, além da senha no `compose.yaml`.
- **O Sonar deu nota A em manutenibilidade** mesmo com um `processJob` tão
  complexo. No perfil usado (`Sonar way core`, 52 regras ativas para Go), as
  regras de complexidade cognitiva (`S3776`), número de parâmetros (`S107`) e
  tamanho de função (`S138`) não estão ativas.

Portanto, os 113 minutos **não representam toda a dívida técnica** do projeto,
só a das regras que o Sonar aplicou.

## PRs definidos

Com base na leitura e nas medições:

| PR | O que muda | Motivo |
| --- | --- | --- |
| T1 | Testes que registram o comportamento atual do `processJob` | Proteger as refatorações |
| R1 | *Extract Function* na execução do FFmpeg | L9 |
| R2 | *Introduce Parameter Object* em `NewTranscodeRunner` | L12, golangci-lint |
| R3 | *Extract Function* no tratamento de interrupções | L8 |
| R4 | *Extract Function* nas etapas do `processJob` | L7, golangci-lint |
| R5 | *Extract Class* para a publicação do resultado | L7; `uploadResult` no golangci-lint |
| R6 | *Move Function* para unificar `ingestPrefixFromSourceKey` | L10 |
| R7 | *Extract Function* em `listen` | golangci-lint |
| S1 | `[[ ]]` no teste de ponta a ponta | Sonar |
| S2 | Retirar a senha do `compose.yaml` | Sonar |
| F1 a F3 | Correções de bugs, cada uma com um teste que falha antes dela | L1, L2 e L3 |

**O que não será refatorado agora:**

- **Os dois *reapers*:** tratam novas tentativas de formas diferentes, então
  juntá-los deixaria as regras menos claras.
- **`Load`, `claimLoop`, `ClaimTranscodeJob` e as duas funções `run`:** passam
  pouco dos limites e têm prioridade menor que os itens acima.
- **L4, L5, L6 e L11:** continuam como dívida conhecida e vão para o relatório
  final.

## Dados e limites da comparação

Os dados estão em [`docs/evidencias/1.0.0`](evidencias/1.0.0). Para salvar cada
medição, o [`scripts/coletar-medicao.sh`](../scripts/coletar-medicao.sh) exige
que a execução no GitHub e a análise do Sonar sejam do mesmo commit.

| Arquivo | Conteúdo |
| --- | --- |
| `origem.json` | Commit, execução e data da coleta; não se aplica ao `golangci.json` corrigido |
| `sonar-*.json` | Métricas, achados, *hotspots* e perfis de regras |
| `golangci.json` | Medição corrigida, com 14 achados |
| `golangci-primeira-execucao.json` | Resultado da primeira execução, com 11 achados |
| `cobertura-por-funcao.txt` | Cobertura do Go por função |
| `prints/` | Telas do GitHub e do SonarQube Cloud |

- **Análise automática:** ao importar o repositório, o Sonar analisou a `1.0.0`
  por conta própria, com outro escopo e sem cobertura. Os totais dela já eram
  conhecidos quando definimos o escopo do Sonar, mas **não foram usados como
  medição inicial**.
- **Cobertura:** o total do Go é 71,8%, porque inclui código gerado e utilitários
  de teste. O Sonar exclui os dois e mede 75,5%. A comparação final usa o valor
  do Sonar.
- **Regras do Sonar:** elas podem mudar entre as medições. Por isso, salvamos
  também os perfis; se algum mudar, o relatório vai informar.
