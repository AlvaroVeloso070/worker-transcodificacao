# Etapa 2: leitura de código

## Técnica

Usamos a **leitura baseada em checklist** (*checklist-based reading*): as
perguntas são definidas com antecedência, e cada trecho é lido para respondê-las.
Ela combina com este código porque os problemas mais graves de um worker, como
dois processos tratando o mesmo job, quase nunca aparecem numa leitura livre ou
na análise estática.

**Versão lida:** tag `1.0.0` (commit `4b3c4fa`). Os links abaixo apontam para ela.

**Como foi feita:** a leitura e este registro foram feitos com a ajuda do Claude
Code. No GitHub, ThiagoTelho aprovou o
[PR 1](https://github.com/AlvaroVeloso070/worker-transcodificacao/pull/1), que
adicionou este registro. Este parágrafo foi atualizado depois, e a seção
[Situação na versão 2.0.0](#situação-na-versão-200) também é posterior a essa
aprovação. Quando o registro foi feito, os achados vinham só da leitura do código
e ainda **não tinham sido reproduzidos**. Depois, as correções de L1, L2 e L3
começaram com testes que reproduziram esses problemas.

## Trecho escolhido

Lemos o `processJob`, que executa cada job do início ao fim, e as funções que
mudam o estado dele no banco. Esse é o ponto mais crítico do projeto: um erro
aqui pode perder vídeos, publicar o resultado errado ou deixar jobs parados.

| Trecho | Papel |
| --- | --- |
| [`processJob`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L177-L361) | Executa o job: download, análise, codificação, publicação e conclusão |
| [`NewTranscodeRunner`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L81-L111) | Cria o executor de jobs |
| [Funções dos jobs em `postgres.go`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/media/postgres.go#L134-L401) | Renovam, concluem, falham, devolvem e recuperam jobs |

Também lemos o código ligado a esse trecho: a fila de exclusão, a execução do
FFmpeg e as funções auxiliares de storage.

## Checklist

| # | Pergunta | Resposta | Achados |
| --- | --- | --- | --- |
| 1 | Toda mudança de estado confere se o job ainda é do worker? | **Não** | L1 |
| 2 | Se o worker perde o job, ele para antes de alterar arquivos? | **Não** | L2 |
| 3 | Cada contador tem um só significado? | **Não** | L3 |
| 4 | Depois de qualquer erro, o job tem um próximo passo rápido? | **Não** | L4 |
| 5 | Os erros de leitura e gravação são verificados? | **Em parte** | L5 |
| 6 | As métricas contam todas as falhas definitivas? | **Não** | L6 |
| 7 | Cada função tem uma só responsabilidade? | **Não** | L7 |
| 8 | Há lógica ou valores repetidos? | **Sim** | L8, L9, L10, L11 |
| 9 | As listas de parâmetros são curtas e claras? | **Não** | L12 |
| 10 | O job volta para a fila no desligamento, sem perder uma tentativa? | **Sim**, no download, na análise e na codificação | – |
| 11 | A playlist principal só é publicada depois dos outros arquivos? | **Sim** | – |

## Achados

### Confiabilidade

| ID | Gravidade | Achado |
| --- | --- | --- |
| L1 | **Alta** | [`FailTranscodeJob`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/media/postgres.go#L291-L307) não confere `locked_by` nem `status`. As outras operações feitas pelo worker (renovar, gravar progresso, concluir e devolver) conferem. Um worker que já perdeu o job pode marcar como falha o trabalho do novo dono. |
| L2 | **Alta** | A [limpeza do destino e a publicação](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L315-L326) usam `context.Background()`, então não param quando o worker perde o job. A posse só é conferida no fim, depois que ele pode ter apagado ou sobrescrito os arquivos do novo dono. Pelo mesmo motivo, o limite de tempo do desligamento não interrompe essas etapas. |
| L3 | **Média** | Na fila de exclusão, [falhas comuns](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/media/postgres.go#L487-L505) e [leases vencidos](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/media/postgres.go#L564-L587) usam o mesmo contador, `attempts`. Com duas falhas comuns e **um** lease vencido, a exclusão para de vez e os arquivos ficam no storage. O comentário de `maxDeletionReapAttempts` diz que o limite só vale para leases vencidos. |
| L4 | **Média** | Se [`CompleteTranscodeJob`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L343-L346) falhar por um erro do banco, o `processJob` só registra o erro e termina. O heartbeat para, e o job fica em `running` até o lease vencer, o que pode levar 30 minutos, embora os arquivos já estejam publicados. |
| L5 | **Baixa** | Os [downloads do original](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L429-L446) e [da capa](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L386-L400) ignoram o erro de `Close` depois da gravação. [`reportProgress`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/platform/transcode/encoder.go#L395-L419) não verifica o erro da leitura. |
| L6 | **Baixa** | Quando o [reaper](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L633-L652) torna uma falha definitiva, ele atualiza só as próprias métricas. As duas que o [`failJob`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L659-L671) atualiza não incluem esse caso, então mostram menos falhas do que houve. |

### Manutenibilidade

| ID | Gravidade | Achado | *Code smell* |
| --- | --- | --- | --- |
| L7 | **Alta** | O [`processJob`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L177-L361) tem 185 linhas e cuida de arquivos temporários, download, validação, codificação, progresso, publicação, métricas e limpeza. | *Long Function* |
| L8 | **Média** | O mesmo `switch` de interrupção aparece 3 vezes, no [download](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L222-L229), na [análise](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L237-L244) e na [codificação](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L302-L309). Se uma cópia for esquecida numa mudança, o job pode ser tratado de forma errada. | *Duplicated Code* |
| L9 | **Média** | Executar o FFmpeg e guardar a saída de erro se repete em [cinco funções](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/platform/transcode/encoder.go#L514-L622). O `encodeLadder` é parecido, mas também acompanha o progresso. | *Duplicated Code* |
| L10 | **Média** | `ingestPrefixFromSourceKey` existe no [worker](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L407-L419) e no [domínio](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/media/service.go#L214-L226), uma com `filepath` e a outra com `path`. Essa função impede que o bucket inteiro seja apagado, então as duas não podem se comportar de formas diferentes. | *Duplicated Code* |
| L11 | **Baixa** | Os bitrates padrão aparecem em [`media`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/media/job.go#L93-L98) e em [`config`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/internal/platform/config/config.go#L126-L134). Os executáveis só usam os de `config`. | *Duplicated Code* |
| L12 | **Média** | [`NewTranscodeRunner`](https://github.com/AlvaroVeloso070/worker-transcodificacao/blob/1.0.0/cmd/worker/transcode_runner.go#L81-L92) recebe 12 parâmetros. Três textos seguidos (`ingestBucket`, `mediaBucket` e `scratchDir`) podem ser trocados sem que o compilador perceba. | *Long Parameter List* |

### O que está bem resolvido

- A reivindicação de jobs com `FOR UPDATE SKIP LOCKED`, testada com dois workers
  ao mesmo tempo.
- As verificações do arquivo original antes de usar o FFmpeg.
- A publicação da playlist principal por último, garantida por um teste.

## O que fazer com a dívida encontrada

| Prioridade | Achados | Proposta |
| --- | --- | --- |
| 1 | – | Escrever testes que registrem o comportamento atual antes de refatorar |
| 2 | L7, L8, L9, L10, L12 | Refatorar em PRs separados, sem mudar o comportamento |
| 3 | L1, L2, L3 | Corrigir em PRs separados das refatorações, cada um começando com um teste que falhe |
| 4 | L4, L5, L6, L11 | Registrar como dívida restante e reavaliar depois da análise estática |

As refatorações vêm antes das correções porque dividir o `processJob` facilita
corrigir e testar L2. Nenhuma refatoração deve mudar o comportamento, nem mesmo
o uso atual de `context.Background()`: isso fica para a correção de L2.

A lista final de PRs só é definida depois da etapa 3, com os resultados da
análise estática.

**Limite conhecido:** a correção prevista para L2 reduz o problema, mas não o
elimina. O storage e o banco não participam da mesma transação, então o worker
ainda pode perder o job entre a verificação e o envio de um arquivo. Para
resolver de vez, cada tentativa precisaria publicar num caminho próprio, e o
banco apontaria para o novo caminho só na conclusão.

## Situação na versão 2.0.0

As seções acima registram a leitura da `1.0.0`. Esta mostra o que mudou depois.
Os códigos dos PRs são os da
[lista definida na etapa 3](analise-estatica.md#prs-definidos).

| Achados | Situação |
| --- | --- |
| L1 | **Tratado (F1).** O worker só registra a falha de um job que ainda esteja em execução em nome dele. |
| L2 | **Reduzido, não eliminado (F2).** O worker confirma que o job ainda é dele antes de limpar o destino. A limpeza e o envio param quando ele percebe que perdeu o job ou quando acaba o prazo do desligamento. Essa percepção pode demorar, porque o lease é renovado a cada 60 segundos. O limite conhecido, descrito acima, continua. |
| L3 | **Tratado (F3).** Os leases vencidos de uma exclusão têm um contador próprio, `expired_leases`, e falhas comuns não gastam mais o limite deles. Nas exclusões que já existiam, ele começa em zero. As que já tinham parado de vez não voltam para a fila. |
| L7 a L10 e L12 | **Refatorados:** L7 (R4 e R5), L8 (R3), L9 (R1), L10 (R6) e L12 (R2). |
| L4, L5, L6 e L11 | **Abertos.** Continuam como dívida conhecida. |

**Outro limite de F1 e F2:** o dono do job é o processo do worker, e não cada
tentativa. Se o lease vencer e outra goroutine do mesmo worker pegar o job, a
conferência do dono não diferencia as duas. Isso foi reproduzido só no acesso ao
banco, e não no worker completo.

**Custo da F2:** um erro passageiro do banco no heartbeat agora também interrompe
a publicação, como já acontecia nas outras etapas. O job fica parado até o lease
vencer, por até cerca de 30 minutos. Antes da F2, esse job era concluído. O custo
foi reproduzido, e a regra do heartbeat continua como dívida conhecida.
