# Relatório do projeto final

**Disciplina:** Implantação e Entrega de Software, 2026/2, Instituto de
Informática da UFG. Professora: Sofia Costa Paiva.

**Integrantes:** Álvaro Veloso e Thiago Telho.

**Projeto:** worker em Go que converte vídeos para streaming. Ele pega jobs de
uma fila no PostgreSQL, gera HLS com o FFmpeg e publica o resultado num storage
compatível com S3. O [README](../README.md) explica como executá-lo, e
[origem.md](origem.md), de onde veio o código.

## Resumo

| Etapa | Entrega | Evidência |
| --- | --- | --- |
| 1 | Repositório público e versão `1.0.0` | [Release 1.0.0](https://github.com/AlvaroVeloso070/worker-transcodificacao/releases/tag/1.0.0) |
| 2 | Leitura baseada em checklist, com 12 achados | [leitura-de-codigo.md](leitura-de-codigo.md) e [PR 1](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/1), aprovado no GitHub por ThiagoTelho |
| 3 | Análise com SonarQube Cloud e golangci-lint | [analise-estatica.md](analise-estatica.md) |
| 4 | Pipeline de CI/CD com Continuous Delivery | [pipeline.md](pipeline.md) |
| 5 | PRs de refatoração, cada um com a sua técnica | [Tabela de PRs](#etapa-5-refatorações) |
| 6 | Pipeline executada em cada PR | [Tabela de execuções](#etapa-6-pipeline-nos-prs) |
| 7 | Nova análise e comparação | [Comparação das seis medições](#etapa-7-comparação) |
| 8 | Versão `2.0.0` e imagem no GHCR | [Release 2.0.0](https://github.com/AlvaroVeloso070/worker-transcodificacao/releases/tag/2.0.0) |

## Etapa 1: repositório e versão inicial

O repositório é público, então pode ser acessado sem convite. A tag `1.0.0`
aponta para o commit
[`4b3c4fa`](https://github.com/AlvaroVeloso070/worker-transcodificacao/commit/4b3c4fa195e9da3a55a12d4f4e40b2908ee2914f).
A release tem só o código, porque a pipeline que publica a imagem ainda não
existia.

Nenhum problema foi criado de propósito, e nada foi refatorado antes da primeira
medição. Na extração, o `processJob` passou de 292 para 185 linhas. **Essa
redução não conta como refatoração:** a comparação começa na `1.0.0`.

![Release 1.0.0 no GitHub](evidencias/1.0.0/prints/github-release-1.0.0.png)

## Etapa 2: leitura de código

A técnica foi a **leitura baseada em checklist**, aplicada ao `processJob`, que
executa cada job do início ao fim, e às funções que mudam o estado do job no
banco. Um erro nesse trecho pode perder vídeos, publicar o resultado errado ou
deixar jobs parados. As 11 perguntas e os achados estão em
[leitura-de-codigo.md](leitura-de-codigo.md).

| Tipo | Achados |
| --- | --- |
| Confiabilidade | **L1:** a falha de um job é registrada sem conferir quem é o dono. **L2:** a publicação continua depois de o worker perder o job. **L3:** a fila de exclusão usa o mesmo contador para falhas comuns e leases vencidos. **L4:** um job pode ficar parado se a conclusão falhar. **L5:** alguns erros de leitura e gravação são ignorados. **L6:** duas métricas não contam todas as falhas definitivas |
| Manutenibilidade | **L7:** `processJob` longo. **L8 a L11:** código e valores repetidos. **L12:** 12 parâmetros no construtor |

Dos seis problemas de confiabilidade registrados na leitura, as ferramentas só
apontaram um, o L2, e de forma indireta. Elas também não apontaram as repetições
L8 a L11. A leitura não encontrou tudo: a
[dívida técnica restante](#dívida-técnica-restante) inclui problemas que ela não
registrou. As ferramentas, por sua vez,
encontraram funções complexas fora do trecho lido e a senha no `compose.yaml`. A
[comparação entre os dois métodos](analise-estatica.md#leitura-e-ferramentas-se-completam)
mostra cada caso.

## Etapa 3: análise estática inicial

A medição inicial foi feita no commit `d33dc68`, cujo código Go, SQL e
dependências são iguais aos da `1.0.0`. A
[análise completa](analise-estatica.md) explica as ferramentas, os limites, cada
achado e a correção feita na medição do golangci-lint (de 11 para 14 achados, sem
mudar nenhum limite).

| Medida | `1.0.0` |
| --- | ---: |
| *Code smells* (Sonar) | 28 |
| Dívida técnica (Sonar) | 113 min |
| Vulnerabilidades e nota de segurança (Sonar) | 2 (E) |
| Cobertura (Sonar) | 75,5% |
| Achados de complexidade, tamanho e parâmetros (golangci-lint) | 14 |

![Resumo da medição inicial no SonarQube Cloud](evidencias/1.0.0/prints/sonar-resumo.png)

Na tela, os mesmos 30 achados aparecem com outros totais, porque o Sonar conta
cada um em todas as qualidades que ele afeta. A
[análise](analise-estatica.md#por-que-a-tela-mostra-números-diferentes) explica a
diferença.

**O Sonar sozinho não bastava.** Ele deu nota A em manutenibilidade, porque as
regras de complexidade cognitiva, tamanho de função e número de parâmetros não
estão ativas no perfil usado. Por isso, usamos também o golangci-lint, com
limites definidos antes da primeira medição.

## Etapa 4: pipeline de CI/CD

A pipeline roda em todo push de branch e em todo PR para a `main`. Ela verifica o
código, roda os testes, constrói a imagem, sobe a aplicação com o Docker Compose
e testa o fluxo completo. Cada commit deve ir num push separado, porque o GitHub
cria uma execução por push, e execuções antigas não são canceladas.

- **Ordem:** lint, testes e build começam juntos. O Sonar usa a cobertura dos
  testes, e o teste de ponta a ponta usa a imagem construída. A publicação vem
  por último.
- **Continuous Delivery:** cada push aprovado na `main` gera uma imagem pronta no GHCR, e uma pessoa decide quando lançar uma versão, criando uma tag. Não
  usamos Continuous Deployment porque não há servidor de produção.
- **Um só build:** a imagem testada é a publicada. No commit `65802a2`, o digest
  da imagem baixada do GHCR sem login é o mesmo da imagem usada no teste de ponta
  a ponta: `sha256:02cb885f…b6b0e9d3`.

As justificativas completas e os limites estão em [pipeline.md](pipeline.md).

A `main` só aceita mudanças por PR, com a branch atualizada e cinco verificações
aprovadas: `Lint`, `Testes`, `Build da imagem`, `Teste de ponta a ponta` e
`SonarCloud Code Analysis`. A regra vale também para administradores. Nenhuma aprovação é exigida: quando a proteção foi criada, todos os PRs saíam de
uma só conta, e o GitHub não deixa o autor aprovar o próprio PR. O único com
aprovação registrada no GitHub é o PR 1.

## Etapa 5: refatorações

As refatorações foram feitas para não mudar o comportamento, e os testes verificam
os casos que cobrem. Antes delas, o T1 criou **testes de
caracterização**, que registram o que o `processJob` fazia e levaram a cobertura
dele de 58,9% para 98,9%. As correções de bugs ficam em PRs separados.

| PR | Técnica (Fowler) | O que mudou | Achado |
| --- | --- | --- | --- |
| [R2 (PR 7)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/7) | *Introduce Parameter Object* | `NewTranscodeRunner` passou de 12 para 6 parâmetros | L12 |
| [R3 (PR 8)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/8) | *Extract Function* | Três cópias do tratamento de interrupções viraram uma | L8 |
| [R4 (PR 9)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/9) | *Extract Function* | O `processJob` foi dividido em etapas | L7 |
| [R5 (PR 10)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/10) | *Extract Class* | A publicação foi para o `resultPublisher` | L7 |
| [R6 (PR 11)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/11) | *Move Function* | Duas versões da mesma função viraram uma | L10 |
| [R7 (PR 12)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/12) | *Extract Function* | Cada conexão do `listen` foi para o `listenOnce` | golangci-lint |
| [R1 (PR 13)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/13) | *Extract Function* | Cinco cópias da execução do FFmpeg viraram o `runFFmpeg` | L9 |

| Outros PRs | O que mudou |
| --- | --- |
| [T1 (PR 5)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/5) | Testes de caracterização |
| [S2 (PR 6)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/6) | Credenciais locais retiradas do `compose.yaml` |
| [S1 (PR 14)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/14) | 9 condições com `[ ]` passaram a usar `[[ ]]` no teste de ponta a ponta. É uma melhoria apontada pelo Sonar, sem uma técnica de Fowler associada |
| [F1 (PR 16)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/16) | Trata o L1: o worker só registra a falha de um job em execução nele. O limite **Dono do job** está na dívida restante |
| [F2 (PR 17)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/17) | Reduz o L2: a publicação para quando o worker percebe que perdeu o job ou quando vence o limite do desligamento. Também muda outro comportamento: se a limpeza do destino falhar, nada é publicado, e isso conta como uma falha comum. Um teste do T1 foi alterado por causa disso |
| [F3 (PR 15)](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/15) | Corrige o L3: os leases vencidos da fila de exclusão têm um contador próprio |

### Bugs reproduzidos antes da correção

Em cada correção, o primeiro commit só muda testes e inclui os que reproduzem o
bug. **Nesse commit, o job Testes falhou, como previsto.** A correção está no
commit seguinte, que passou. Na F3, ele foi enviado antes de a execução do
primeiro terminar. A ordem mostrada é a dos commits, e não a data em que cada
correção foi escrita:

| PR | Só testes | Correção |
| --- | --- | --- |
| F1 | `486367c`: [46657160387](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46657160387), com falha nos 11 casos esperados | `194b000`: [46657723733](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46657723733), aprovada |
| F2 | `0f7d475`: [46661385917](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46661385917), com falha nos 5 casos esperados | `8672796`: [46661977370](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46661977370), aprovada |
| F3 | `18aeb2f`: [46653312770](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46653312770), com falha no teste esperado | `33b79bc`: [46653422490](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46653422490), aprovada |

Um subagente do Claude Code que não participou das correções revisou as três
juntas. Ele não encontrou nada que impedisse o merge, mas apontou problemas e
testes que faltavam. Na F2, o terceiro commit, `3bb33b1`, acrescentou testes para
o cancelamento durante a limpeza do destino e a conferência do dono. Os outros pontos que continuam abertos estão na
[dívida técnica restante](#dívida-técnica-restante). Os registros completos dessa
revisão não foram salvos no repositório.

### Resultado nas funções refatoradas

| Função | Medida | `1.0.0` | Depois do R7 |
| --- | --- | ---: | ---: |
| `processJob` | Linhas, com comentários | 185 | **63** |
| | Instruções | 94 | **38** |
| | Complexidade cognitiva | 27 | **8** |
| | Complexidade ciclomática | 24 | **8** |
| | Cobertura dos testes Go | 58,9% | **100%** |
| `uploadResult`, agora `upload` | Complexidade cognitiva | 24 | **14** |
| `listen` | Complexidade cognitiva | 21 | **5**, mais 7 no `listenOnce` |

As medidas de tamanho e complexidade são do golangci-lint 2.12.2, executado na
`1.0.0` e no commit `08151a3` com os limites no mínimo, para mostrar também o que
está abaixo dos limites normais. O número de linhas foi contado no código. A cobertura vem das medições salvas, e o aumento dela vem quase todo do T1, e não
das refatorações. Na `2.0.0`, o `processJob` tem 61 linhas e 36 instruções. As
complexidades desta tabela não mudaram.

### Os testes detectam erros?

Para conferir, colocamos erros de propósito numa cópia do código, um por vez
(mutações):

- **T1:** os testes detectaram os 38 erros. Um deles só era percebido porque
  derrubava a execução. O teste foi ajustado, e esse erro foi testado de novo; os
  outros 37 não foram repetidos.
- **R3 a R7:** dos 32 erros, um não foi detectado na primeira vez: as goroutines
  do job podiam continuar rodando depois do fim dele. Por isso, criamos um teste e o colocamos num commit antes do R4, depois de
  conferir que ele passava no código antigo. Com ele, esse erro passou a ser
  detectado. Dos demais, 29 foram testados
  antes de esse teste existir e não foram repetidos.

## Etapa 6: pipeline nos PRs

Cada push numa branch com PR aberto gera duas execuções: uma testa a branch, e a
outra, o resultado do merge. A tabela mostra a do PR, no commit que foi mesclado.

| PR | Commit | Execução do PR | Resultado |
| --- | --- | --- | --- |
| T1 (PR 5) | `ac57c22` | [46487244135](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46487244135) | Aprovada |
| S2 (PR 6) | `1f8729c` | [46489836203](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46489836203) | Aprovada |
| R2 (PR 7) | `8c4b24b` | [46497872920](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46497872920) | Aprovada, depois da [reprovação do primeiro commit](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46496966275) |
| R3 (PR 8) | `08e0448` | [46498701715](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46498701715) | Aprovada |
| R4 (PR 9) | `bfbb80c` | [46499406871](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46499406871) | Aprovada |
| R5 (PR 10) | `eb3fe93` | [46500099209](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46500099209) | Aprovada |
| R6 (PR 11) | `4df410c` | [46500969867](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46500969867) | Aprovada |
| R7 (PR 12) | `1bbd8eb` | [46501767124](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46501767124) | Aprovada |
| R1 (PR 13) | `17231c2` | [46653182726](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46653182726) | Aprovada |
| S1 (PR 14) | `e88eb9f` | [46655449766](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46655449766) | Aprovada |
| Leitura de código (PR 1) | `1d3c74b` | [46657100928](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46657100928) | Aprovada |
| F1 (PR 16) | `ac20493` | [46659204882](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46659204882) | Aprovada |
| F2 (PR 17) | `c896487` | [46663607336](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46663607336) | Aprovada |
| F3 (PR 15) | `ef94b16` | [46665217892](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46665217892) | Aprovada |
| Versão 2.0.0 (PR 18) | `b0eb939` | [46669195008](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46669195008) | Aprovada |

Os PRs 2 e 3 são de antes da pipeline completa, então só rodaram a análise
estática. O PR 4 criou a pipeline e já foi testado por ela. As execuções dos commits
mesclados, todas aprovadas, são [46480498087](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46480498087) (PR 2), [46484197319](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46484197319)
(PR 3) e [46485305368](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46485305368) (PR 4).

Desde o PR 4, os 35 commits dos PRs 4 a 18 e os 2 de atualização do PR 1 têm uma
execução de push e outra de PR. Os 16 pushes feitos na `main` até a tag `2.0.0`
também passaram na pipeline e publicaram uma imagem. Os commits anteriores à
pipeline não foram verificados por ela.

O PR final, que publica este relatório, não está na tabela, porque a execução
dele só existe depois que o relatório fica pronto.

### Quando a pipeline impediu um merge

No primeiro commit do R2, a cobertura do código novo ficou em **47,1%**, e o
mínimo do quality gate é 80%. A [execução
falhou](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46496966275),
e a proteção da `main` bloqueou uma tentativa de merge. Nenhum teste do Go cobria
a passagem das configurações para o runner e, por isso, nenhum perceberia uma
troca dos buckets. No segundo commit, esse trecho foi extraído para uma função
testada. Com os buckets trocados de propósito, o novo teste falhou. A cobertura
do código novo subiu para 94,1%, e **nenhuma regra mudou**.

### Uma limitação nas telas do Sonar

Em alguns PRs, os commits foram enviados com poucos segundos de diferença, e a
análise de um commit antigo terminou por último. Por isso, as páginas dos PRs 9, 12 e 13 no Sonar mostram o primeiro commit, e não o que foi mesclado. Os merges são
válidos: o commit mesclado de cada PR tem a própria verificação
`SonarCloud Code Analysis` aprovada no GitHub. Nesses três PRs, a evidência é a
verificação do GitHub, e não a página do Sonar.

## Etapa 7: comparação

Todas as medições usam o mesmo escopo, as mesmas exclusões, os mesmos limites e
as mesmas versões do Go, do golangci-lint e do scanner do Sonar. Não registramos
as versões dos analisadores no servidor do Sonar, mas os perfis de regras são
iguais nas seis medições. Na
configuração, só mudaram o número da versão no Sonar e a opção do golangci-lint
que
[revelou 3 achados da `1.0.0`](analise-estatica.md#correção-na-medição-do-golangci-lint),
já aplicada ao resultado inicial. Nenhum achado foi descartado ou marcado
como falso positivo. Medimos em vários pontos para separar o efeito de cada grupo
de mudanças:

| Medição | O que entrou desde a anterior | Commit | Execução |
| --- | --- | --- | --- |
| `1.0.0` | – | `d33dc68` | [46481111898](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46481111898) |
| `apos-testes` | Documentação, pipeline e T1 | `2e325d6` | [46487963604](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46487963604) |
| `apos-s2` | S2 | `f536059` | [46490594355](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46490594355) |
| `apos-r2-r7` | R2 a R7 | `08151a3` | [46502373983](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46502373983) |
| `apos-refatoracoes` | R1 e S1 | `406af6e` | [46656053437](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46656053437) |
| `2.0.0` | Leitura de código, F1, F2, F3 e a nova versão no Sonar | `3b5c72b` | [46670067478](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46670067478) |

### Resultados

| Medida | `1.0.0` | `apos-testes` | `apos-s2` | `apos-r2-r7` | `apos-refatoracoes` | `2.0.0` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| **Achados do golangci-lint** | 14 | 14 | 14 | **8** | 8 | **8** |
| *Code smells* | 28 | 28 | 28 | 22 | 13 | **12** |
| *Code smells* por mil linhas | 7,76 | 7,16 | 7,11 | 5,50 | 3,26 | 2,99 |
| Dívida técnica (min) | 113 | 113 | 113 | 83 | 65 | **60** |
| Dívida técnica por mil linhas (min) | 31,33 | 28,91 | 28,69 | 20,76 | 16,32 | 14,95 |
| Vulnerabilidades (nota de segurança) | 2 (E) | 2 (E) | 1 (B) | 1 (B) | 1 (B) | 1 (B) |
| Bugs, *security hotspots* e duplicação | 0 | 0 | 0 | 0 | 0 | 0 |
| Cobertura (%) | 75,5 | 78,3 | 78,2 | 79,5 | 79,6 | **80,3** |
| Complexidade cognitiva total | 408 | 408 | 408 | 397 | 397 | 401 |
| Complexidade cognitiva por mil linhas | 113,11 | 104,37 | 103,61 | 99,27 | 99,65 | 99,93 |
| Complexidade ciclomática total | 569 | 569 | 569 | 577 | 576 | **582** |
| Complexidade ciclomática por mil linhas | 157,75 | 145,56 | 144,49 | 144,29 | 144,58 | 145,03 |
| Funções | 145 | 145 | 145 | 157 | 158 | **159** |
| Linhas de código | 3.607 | 3.909 | 3.938 | 3.999 | 3.984 | 4.013 |

As medidas são do Sonar, exceto a primeira linha. As notas de manutenibilidade e
confiabilidade foram A em todas as medições. O script
[`gerar-tabelas.sh`](evidencias/gerar-tabelas.sh) calcula os valores a partir dos
arquivos salvos:

```bash
docs/evidencias/gerar-tabelas.sh 1.0.0 apos-testes apos-s2 apos-r2-r7 apos-refatoracoes 2.0.0
```

```mermaid
xychart-beta
    title "Achados do golangci-lint"
    x-axis ["1.0.0", "T1", "S2", "R2-R7", "R1 e S1", "2.0.0"]
    y-axis "Achados" 0 --> 15
    bar [14, 14, 14, 8, 8, 8]
```

```mermaid
xychart-beta
    title "Code smells no Sonar"
    x-axis ["1.0.0", "T1", "S2", "R2-R7", "R1 e S1", "2.0.0"]
    y-axis "Code smells" 0 --> 30
    bar [28, 28, 28, 22, 13, 12]
```

### De onde veio a queda no Sonar

Dos 16 *code smells* a menos, **10 foram corrigidos, e 6 só deixaram de
aparecer**:

| Mudança | Regra | *Code smells* | Dívida | É uma correção? |
| --- | --- | ---: | ---: | --- |
| R2 a R7 | `go:S8239` | −6 | −30 min | **Não.** Duas saíram porque 3 chamadas repetidas viraram uma. Três foram para uma função que não recebe um contexto. A outra saiu porque a limpeza e o envio, os dois alertas do L2, passaram a receber o contexto de uma só chamada. Nesse ponto, o L2 continuava igual |
| S1 | `shell:S7688` | −9 | −18 min | **Sim.** As 9 condições apontadas passaram a usar `[[ ]]` |
| F2 | `go:S8239` | −1 | −5 min | **Sim.** A limpeza e a publicação passaram a usar o contexto do job. Esse alerta reunia os dois que apontavam o L2 na `1.0.0` |
| **Total** | | **−16** | **−53 min** | |

Os outros 12 alertas `go:S8239` continuam abertos. Trocar todos os contextos, como
a regra sugere, [criaria bugs](analise-estatica.md#por-que-não-trocar-todos-os-contextos).

### O que os números mostram

- **O efeito das refatorações aparece mais no golangci-lint.** Os achados caíram
  de 14 para 8, e nenhum novo apareceu. Os 8 que restam já estavam na `1.0.0`.
- **Nem toda refatoração reduz os achados do golangci-lint.** R1, R3 e R6 não
  reduziram nenhum. Pela comparação do código, o R3 explica 2 dos 6 alertas
  `go:S8239` a menos no Sonar, mas só porque juntou chamadas repetidas. O ganho
  dos três foi juntar código repetido, para que uma mudança não seja
  esquecida em alguma cópia.
- **As ferramentas não mostram as principais correções.** O L1 e o L3 não
  apareciam nelas, e o L2 só aparecia de forma indireta. A evidência dessas
  correções são os [testes que falham sem elas](#bugs-reproduzidos-antes-da-correção).
- **A nota de segurança subiu de E para B** com o S2, que retirou a senha do
  código. O item restante (`go:S5332`) é um falso positivo com a configuração
  padrão, porque o healthcheck só acessa o próprio container. Mesmo assim, ele
  continua aberto.
- **A cobertura subiu de 75,5% para 80,3%.** O primeiro aumento veio do T1. Os
  seguintes vieram de mudanças que também incluíram testes, então não são só
  efeito das refatorações. A diferença entre 78,3% e 78,2% não é uma piora: o
  código Go é igual nas duas medições. A única função com cobertura diferente foi
  `listen`, provavelmente pelo momento em que cada evento ocorreu durante os
  testes.

### O que piorou ou exige cuidado

- **A complexidade ciclomática total subiu de 569 para 582**, e o número de
  funções, de 145 para 159. Nas refatorações, o código foi dividido em partes mais
  simples, mas há mais partes, e cada função soma pelo menos 1 à complexidade
  ciclomática. No período das correções, de `apos-refatoracoes` para `2.0.0`, as
  duas complexidades totais subiram: a ciclomática, de 576 para 582, e a
  cognitiva, de 397 para 401. Mesmo assim, a cognitiva ficou abaixo da inicial
  (408).
- **A F2 também tem um custo:** um erro passageiro do banco no heartbeat pode
  deixar parado um job que antes seria concluído. Ele está na
  [dívida técnica restante](#dívida-técnica-restante).
- **O `upload` ficou perto do limite**, com complexidade cognitiva 14 depois do
  R7, e o limite é 15. Não o dividimos mais para manter toda a ordem de envio num
  só lugar.
- **As medidas por mil linhas exageram a melhora.** Entre as duas primeiras
  medições, o total de linhas cresceu por causa da pipeline e do script de
  medição, sem nenhuma mudança no Go de produção. Só isso reduziu os *code
  smells* por mil linhas de 7,76 para 7,16. Por isso, usamos principalmente os
  números absolutos.
- **O quality gate da `2.0.0` não serve para comparar as versões.** O projeto usa
  o modo `previous_version`, que define o código novo pela troca de versão. Na análise da `2.0.0`, o Sonar considerou código novo só o que entrou depois da
  análise de `45fe32e`, o merge da F3 e o último analisado com a versão `1.0.0` no
  Sonar. Foram só documentação e o número da versão, e a cobertura nem foi
  avaliada. Isso não afeta a
  tabela acima, que usa medidas do código inteiro.

## Etapa 8: versão 2.0.0

A tag `2.0.0` foi criada no mesmo commit da medição final,
[`3b5c72b`](https://github.com/AlvaroVeloso070/worker-transcodificacao/commit/3b5c72bb2a5fa1ce05b789e909ec2e224ec0c374). O resultado dessa
medição e este relatório entraram na `main` depois da tag, porque dependem dela ou
da execução desse commit.

| Item | Evidência |
| --- | --- |
| CI do commit na `main` | [Execução 46670067478](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46670067478) |
| Pipeline da release | [Execução 46670965258](https://github.com/AlvaroVeloso070/worker-transcodificacao/actions/runs/46670965258), com os quatro jobs aprovados |
| Release | [2.0.0](https://github.com/AlvaroVeloso070/worker-transcodificacao/releases/tag/2.0.0) |
| Imagem | `ghcr.io/alvaroveloso070/worker-transcodificacao:2.0.0` |
| Digest | `sha256:b977c52b082356c1761553920e46886803e62e4b8a4937d10076107e9fe52a9a` |

**A release não fez outro build.** Ela encontrou a imagem que o CI tinha publicado
para o commit, rodou o teste de ponta a ponta nela e criou a tag `2.0.0` para essa
mesma imagem. Antes da release, o GHCR mostrava para a imagem `sha-3b5c72b…` o
mesmo digest registrado no artefato do CI. Depois, sem login, a tag `2.0.0`
mostrou esse mesmo digest, e a imagem foi baixada por ele. Para baixar:

```bash
docker pull ghcr.io/alvaroveloso070/worker-transcodificacao:2.0.0
```

## Dívida técnica restante

| Item | Situação |
| --- | --- |
| L4 | Se a conclusão falhar por um erro do banco, o job pode ficar parado até o lease vencer |
| L5 | Alguns erros de leitura e gravação são ignorados |
| L6 | Duas métricas não contam as falhas definitivas registradas pelo reaper |
| L11 | Os bitrates padrão aparecem em dois lugares |
| L2, depois da F2 | O storage e o banco não participam da mesma transação, então o risco diminui, mas não acaba. Para eliminá-lo, cada tentativa teria que publicar num caminho próprio, e o banco passaria a apontar para ele só na conclusão |
| Heartbeat depois da F2 | Um erro passageiro do banco no heartbeat também interrompe a publicação, como já acontecia nas outras etapas. O job fica parado até o lease vencer, por até cerca de 30 minutos, com o destino limpo e refeito só em parte. **Antes da F2, esse job era concluído.** Isso foi reproduzido. Pela leitura do código, o reaper conta uma tentativa depois disso e, na terceira, a falha é definitiva. Uma correção possível é abandonar o job na hora só quando o banco confirmar que ele foi perdido e, nos outros erros, tentar de novo por um tempo limitado, bem antes de o lease vencer |
| Heartbeat sem tempo limite | Uma consulta travada pode atrasar, sem limite, a percepção de que o job foi perdido. Num teste com o heartbeat travado e o job já com outro worker, todos os arquivos foram enviados, mas a conclusão foi recusada |
| Dono do job | O dono é o processo, e não a tentativa, então a conferência não diferencia duas goroutines do mesmo worker. Isso foi reproduzido só no acesso ao banco, e não no worker completo |
| Limpeza incompleta no storage | O `DeletePrefix` ignora os arquivos que o S3 não conseguiu apagar, quando eles vêm numa resposta de sucesso. Isso foi reproduzido no cliente, com um servidor S3 simulado. Os efeitos na publicação e na fila de exclusão foram vistos só no código |
| Desligamento durante uma exclusão | O lease dessa exclusão vence e conta para o limite, como se o worker tivesse caído. Com três desligamentos, a exclusão parou de vez. No teste, os leases foram vencidos manualmente. Isso já acontecia antes da F3 |
| Dono na fila de exclusão | Nem a falha nem a conclusão de uma exclusão conferem o dono. No teste, uma falha registrada com atraso devolveu à fila uma exclusão que já tinha parado de vez. Os outros casos foram vistos só no código, e tudo isso já existia |
| Teste da espera na fila de exclusão | Os testes só conferem a primeira espera depois de um lease vencido, de 1 minuto, e não o aumento para 2 |
| `TestProcessJob_Shutdown` | Falhou uma vez na revisão, com um erro colocado de propósito no código, sem que um subteste falhasse. O log não foi salvo, e a causa é desconhecida. Com esse mesmo erro, passou nas duas repetições. No código sem alterações, passou nas 23 execuções repetidas da revisão. Se for uma falha que aparece só às vezes, a pipeline pode falhar sem motivo |
| Licença do FFmpeg na imagem | A imagem `2.0.0` inclui o FFmpeg (GPLv3) e um aviso com o link da licença, mas **não o texto dela**. Os links do código-fonte são gerais e não indicam a versão exata. Também falta revisar os avisos das outras bibliotecas. Corrigir isso exige uma imagem e uma versão novas |
| Versão do Go | A pipeline procura vulnerabilidades com o Go 1.26.11, do `go.mod`, mas a imagem é compilada com o Go 1.27. Na conferência final, os binários publicados, feitos com o Go 1.27.4, não tinham vulnerabilidades conhecidas |
| `status` depois da exclusão | O `status` ainda mostra `ready`, mesmo depois que os arquivos foram apagados, e o `delete` não confirma nada. O README avisa |
| Campos de corte (`trim`) | Existem no banco, mas nenhum código de produção os preenche |
| Funções ainda acima dos limites | As duas `run`, `Load`, `claimLoop`, `ClaimTranscodeJob`, `ReapExpiredTranscodeLeases` e `ReapExpiredMediaDeletionLeases` |
| `go:S8239` e `go:S5332` | Continuam abertos no Sonar; as [avaliações](analise-estatica.md#análise-dos-achados-do-sonar) estão na análise |

## Como o trabalho foi feito

- **Inteligência artificial:** a extração do código, a leitura, os testes, as refatorações, as correções, a pipeline e a documentação foram feitos com a ajuda do Claude
  Code, da Anthropic. Os commits feitos com essa ajuda têm a linha
  `Co-Authored-By: Claude`.
- **Patches:** os PRs 13, 14 e 15 (R1, S1 e F3) foram preparados com a mesma
  ajuda, como patches sem autor. ThiagoTelho fez os commits, iguais a esses
  patches, e abriu os PRs.
- **Contas:** ThiagoTelho abriu os PRs 13, 14 e 15. Os outros foram abertos pela
  conta AlvaroVeloso070, que também fez todos os merges e atualizou as branches.
  ThiagoTelho aprovou o PR 1 no GitHub. Depois, a branch só foi atualizada com a
  `main`, e o texto não mudou.

## Como conferir

- **Conferência final:** outro subagente do Claude Code seguiu o README num clone
  anônimo da tag `2.0.0`, com nomes próprios para o projeto e a imagem, para não
  afetar outros ambientes. O lint, a conferência do sqlc, a busca de
  vulnerabilidades e todos os testes passaram, assim como o teste de ponta a ponta
  com a imagem publicada. O `TestProcessJob_Shutdown` passou nas 15 repetições. O
  build sem cache e a recuperação da senha não foram testados. Nessa conferência,
  os testes usaram o FFmpeg 7.1 do computador, e não o 9.0 da imagem.
- **Segredos e e-mails:** o gitleaks só apontou falsos positivos: o identificador
  da análise do Sonar nos `origem.json` e hashes do `go.sum`. Em todos os commits
  e tags publicados até a conferência, os e-mails são noreply.
- **Aplicação:** siga o [README](../README.md#como-executar) num clone novo.
- **Testes e lint:** execute `make lint` e `make test`.
- **Tabelas:** execute o `gerar-tabelas.sh`, como mostrado na etapa 7.
- **Medições:** em cada pasta de [evidencias](evidencias), o `origem.json` mostra
  o commit, a execução e a análise do Sonar. A exceção é o `golangci.json` da
  `1.0.0`, corrigido depois, como explica a
  [análise estática](analise-estatica.md#correção-na-medição-do-golangci-lint).
  Em 01/12/2026, a API pública do Sonar já não mostrava as análises das quatro
  primeiras medições. Para elas, a evidência são os arquivos salvos e as execuções
  no GitHub. A análise de 30/11 que ainda aparece é a automática, sem cobertura, e
  não a medição inicial.
