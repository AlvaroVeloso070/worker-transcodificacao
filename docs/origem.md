# Origem do código

O enunciado pede um projeto que já tenha uma primeira versão. Este repositório
foi extraído do **ClipVault**, uma rede social de clipes de jogos desenvolvida
antes por um integrante do grupo. O ClipVault é privado e tem API, site,
aplicativo para Windows e um worker. Aqui está só a parte do worker que
transcodifica vídeos e apaga os arquivos deles.

As listas e os números desta página são da versão `1.0.0`. Eles não incluem as
mudanças feitas depois, salvo quando o texto avisa.

## Por que o histórico começa do zero

O histórico do ClipVault inclui partes privadas que não fazem parte deste
trabalho. Por isso, copiamos apenas os arquivos necessários para um repositório
novo, e a versão `1.0.0` é o ponto de partida da análise.

## O que foi aproveitado

- A fila de transcodificação: reivindicação de jobs, *lease*, *heartbeat*,
  *reaper*, novas tentativas e desligamento.
- A geração de HLS, mezanino e capa com o FFmpeg, e a análise com o FFprobe.
- A publicação no storage e a fila de exclusão de arquivos.
- As métricas, o healthcheck, o acesso ao storage S3 e os testes dessas partes.

## O que foi removido

| Removido | Motivo |
| --- | --- |
| Transmissões ao vivo, notificações, planos e cotas, moderação, atividade, busca e downloads | Não fazem parte da transcodificação |
| Vídeos já codificados no navegador | Dependem do site, que não está aqui |
| NATS e Redis | Eram usados para avisos em tempo real, cache e outras funções removidas; a fila funciona só com o PostgreSQL |
| Eleição de líder | As filas já usam `SKIP LOCKED`, e o resto das tarefas que dependiam de um líder saiu |
| Coleta de arquivos órfãos e nova tentativa pedida pelo usuário | Eram acionadas pelo resto do sistema; aqui, `clipctl delete` apaga a origem de um job que falhou |

Nessa remoção, o `processJob`, função principal do worker, passou de 292 para
185 linhas. Essa redução **não é resultado das refatorações deste trabalho**: a
comparação começa na `1.0.0`, já sem as partes acima.

## O que foi adaptado

- Na `1.0.0`, o banco tinha uma única migration, com as cinco tabelas usadas
  aqui. Os índices das filas e os dois gatilhos de aviso foram mantidos, e o
  código do sqlc foi gerado de novo. Depois, a correção do achado
  [L3](leitura-de-codigo.md#confiabilidade) acrescentou a migration `00002`, que
  cria a coluna `expired_leases` em `media_deletions`.
- O módulo Go, as variáveis de ambiente (`WORKER_*`) e as métricas (`worker_*`)
  receberam nomes neutros.
- Comentários e mensagens de log foram traduzidos e atualizados. Uma ferramenta
  comparou o código antes e depois da tradução dos comentários para confirmar
  que só eles mudaram. Nomes no código, textos de erro internos e descrições das
  métricas continuam em inglês.
- Os vídeos de teste foram gerados de novo só com imagem e som sintéticos; o
  comando está em `scripts/gerar-fixtures.sh`.
- Os testes do que saiu foram removidos. Os demais foram mantidos e ajustados
  apenas onde dependiam das partes removidas.

## O que foi criado para este repositório

- O `clipctl`, que envia vídeos e cria os jobs no lugar da API, e seus testes.
- O `compose.yaml`, o `Makefile` e o teste de ponta a ponta. O `Dockerfile` foi
  adaptado do original.
- Esta documentação.

## Regra da versão 1.0.0

**Nenhum problema foi criado de propósito, e nada foi refatorado antes da
primeira medição.** Os problemas analisados no trabalho já existiam no código de
origem ou surgiram na extração.

## Números da versão 1.0.0

| Medida | Valor |
| --- | ---: |
| Linhas de Go de produção, com comentários e sem código gerado | 4.405 |
| Linhas de Go geradas pelo sqlc | 544 |
| Linhas de Go de testes e utilitários de teste | 4.797 |
| Funções de teste | 155 |

## Uso de inteligência artificial

A extração, a documentação e as mudanças foram feitas com a ajuda do Claude
Code, da Anthropic. Os commits feitos com essa ajuda têm a linha
`Co-Authored-By: Claude`.
