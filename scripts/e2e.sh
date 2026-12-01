#!/usr/bin/env bash
# Teste de ponta a ponta: sobe o ambiente completo com o Docker Compose e
# confere o resultado com psql e com um cliente S3 independente do clipctl.
#
# Na pipeline, SEM_BUILD=1 garante que o teste use a imagem já construída.
set -euo pipefail
cd "$(dirname "$0")/.."
./scripts/preparar-env.sh

LOGS="${E2E_LOGS:-tmp/e2e}"
FIXTURES="$PWD/internal/platform/transcode/testdata"
TRABALHO="$(mktemp -d)"
mkdir -p "$LOGS"

dc() { docker compose --profile ferramentas "$@"; }
sql() { dc exec -T postgres psql -U worker -d worker -At -v ON_ERROR_STOP=1 -c "$1"; }
s3() { dc run --rm -T --no-deps aws "$@"; }
metrica() { curl -fsS http://127.0.0.1:9090/metrics | awk -v nome="$1" '$1 == nome { print $2; achou = 1 } END { if (!achou) print 0 }'; }
passo() { printf '\n== %s\n' "$1"; }
falhar() { echo "FALHOU: $1" >&2; exit 1; }
igual() { [[ "$2" = "$3" ]] || falhar "$1: esperado '$2', obtido '$3'"; echo "ok: $1 = $3"; }

# aguardar DESCRIÇÃO SEGUNDOS COMANDO...: repete até dar certo ou dar o tempo.
aguardar() {
  local descricao="$1" limite=$((SECONDS + $2)); shift 2
  until "$@"; do
    [[ "$SECONDS" -lt "$limite" ]] || falhar "tempo esgotado: $descricao"
    sleep 2
  done
  echo "ok: $descricao"
}

finalizar() {
  local codigo=$?
  dc ps -a > "$LOGS/containers.txt" 2>&1 || true
  dc logs --no-color > "$LOGS/servicos.log" 2>&1 || true
  [[ "$codigo" -eq 0 ]] || tail -n 60 "$LOGS/servicos.log" >&2
  dc down -v --remove-orphans > /dev/null 2>&1 || true
  rm -rf "$TRABALHO"
  exit "$codigo"
}
trap finalizar EXIT

saudavel() { [[ "$(docker inspect -f '{{.State.Health.Status}}' "$(dc ps -q worker)" 2>/dev/null)" = healthy ]]; }
sql_igual() { [[ "$(sql "$1")" = "$2" ]]; }
enfileirar() { # enfileirar DIRETÓRIO ARQUIVO [opções]
  local dir="$1" arquivo="$2"; shift 2
  dc run --rm -T --no-deps -v "$dir:/entrada:ro,z" clipctl enqueue --file "/entrada/$arquivo" "$@"
}
campo() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }
objetos() { s3 s3api list-objects-v2 --bucket "$1" --prefix "$2" --query 'Contents[].Key' --output text | tr '\t' '\n' | sed '/^None$/d;/^$/d'; }
sem_objetos() { local lista; lista="$(objetos "$1" "$2")" && [[ -z "$lista" ]]; }

passo "Subindo o ambiente"
dc down -v --remove-orphans > /dev/null 2>&1 || true
# Todos os serviços usam a mesma imagem, então ela é construída uma vez só.
[[ "${SEM_BUILD:-0}" = 1 ]] || dc build worker
dc up -d --no-build worker
aguardar "worker saudável" 120 saudavel

passo "Sucesso: transcodificação completa"
antes="$(metrica 'worker_transcode_jobs_total{outcome="success"}')"
saida="$(enfileirar "$FIXTURES" sample.mp4 --duration 5)"
clipe="$(campo clipId <<<"$saida")"; origem="$(campo sourceKey <<<"$saida")"
[[ -n "$clipe" ]] && [[ -n "$origem" ]] || falhar "o clipctl não informou os IDs: $saida"
aguardar "job concluído" 180 sql_igual "SELECT status FROM transcode_jobs WHERE clip_id = '$clipe'" succeeded
igual "progresso" 100 "$(sql "SELECT progress FROM transcode_jobs WHERE clip_id = '$clipe'")"
igual "mídia" ready "$(sql "SELECT status FROM media_assets WHERE clip_id = '$clipe'")"
igual "clipe" published "$(sql "SELECT status FROM clips WHERE id = '$clipe'")"
igual "qualidades" "480p30,720p30" "$(sql "SELECT string_agg(name, ',' ORDER BY name) FROM media_renditions WHERE clip_id = '$clipe'")"

objetos media "clips/$clipe/" > "$TRABALHO/objetos.txt"
for arquivo in hls/master.m3u8 hls/720p30/index.m3u8 hls/480p30/index.m3u8 hls/audio/index.m3u8 \
  hls/720p30/seg-00000.m4s hls/480p30/seg-00000.m4s hls/audio/seg-00000.m4s; do
  grep -qx "clips/$clipe/$arquivo" "$TRABALHO/objetos.txt" || falhar "arquivo não publicado: $arquivo"
done
for coluna in mezzanine_key poster_key; do
  chave="$(sql "SELECT $coluna FROM media_assets WHERE clip_id = '$clipe'")"
  grep -qx "$chave" "$TRABALHO/objetos.txt" || falhar "arquivo não publicado: $coluna ($chave)"
done
echo "ok: $(wc -l < "$TRABALHO/objetos.txt") arquivos publicados"

mkdir -m 777 "$TRABALHO/hls"
dc run --rm -T --no-deps --user "$(id -u):$(id -g)" -v "$TRABALHO/hls:/saida:z" aws \
  s3 sync "s3://media/clips/$clipe/hls" /saida --only-show-errors
streams="$(dc run --rm -T --no-deps -v "$TRABALHO/hls:/hls:ro,z" --entrypoint /usr/local/bin/ffprobe clipctl \
  -v error -allowed_extensions ALL -show_entries stream=codec_type -of csv=p=0 /hls/master.m3u8 | tr -d ',\r' | sort -u | xargs)"
igual "conteúdo do HLS, segundo o ffprobe" "audio video" "$streams"

# O worker apaga a origem e atualiza a métrica logo depois de concluir o job.
aguardar "origem apagada" 15 sem_objetos ingest "$(dirname "$origem")/"
depois="$(metrica 'worker_transcode_jobs_total{outcome="success"}')"
igual "aumento da métrica de sucesso" 1 "$((depois - antes))"

passo "Falha: arquivo que não é vídeo"
echo "isto não é um vídeo" > "$TRABALHO/invalido.mp4"
chmod 755 "$TRABALHO"; chmod 644 "$TRABALHO/invalido.mp4"
saida="$(enfileirar "$TRABALHO" invalido.mp4)"
invalido="$(campo clipId <<<"$saida")"; origem_invalida="$(campo sourceKey <<<"$saida")"
aguardar "primeira tentativa registrada" 60 sql_igual "SELECT attempts FROM transcode_jobs WHERE clip_id = '$invalido'" 1
igual "job de volta à fila, no futuro e com erro" t \
  "$(sql "SELECT status = 'queued' AND run_after > now() AND last_error <> '' FROM transcode_jobs WHERE clip_id = '$invalido'")"
igual "origem mantida para nova tentativa" "$origem_invalida" "$(objetos ingest "$(dirname "$origem_invalida")/")"

passo "Exclusão: arquivos e fila limpos"
dc run --rm -T --no-deps clipctl delete --clip "$clipe"
aguardar "fila de exclusão vazia" 90 sql_igual "SELECT COUNT(*) FROM media_deletions WHERE clip_id = '$clipe'" 0
sem_objetos media "clips/$clipe/" || falhar "ainda há arquivos do clipe apagado"
echo "ok: nenhum arquivo do clipe no storage"

passo "Desligamento: SIGTERM sem job em andamento"
worker="$(dc ps -q worker)"
dc stop worker > /dev/null 2>&1
igual "código de saída do worker" 0 "$(docker inspect -f '{{.State.ExitCode}}' "$worker")"

passo "Teste de ponta a ponta concluído com sucesso"
