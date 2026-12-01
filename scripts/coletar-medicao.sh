#!/usr/bin/env bash
# Salva os resultados de uma medição em docs/evidencias/<nome>/.
#
#   scripts/coletar-medicao.sh NOME ID_DA_EXECUCAO
#
# Precisa de gh (autenticado), curl, jq e Go. A API do Sonar é consultada sem
# login. O script para se a última análise da main no Sonar não for do mesmo
# commit da execução informada.
set -euo pipefail
cd "$(dirname "$0")/.."

NOME="${1:?informe o nome da medição, por exemplo 1.0.0}"
EXECUCAO="${2:?informe o ID da execução no GitHub Actions}"
REPO=AlvaroVeloso070/worker-transcodificacao
PROJETO=AlvaroVeloso070_worker-transcodificacao
ORG=alvaroveloso
API=https://sonarcloud.io/api
DESTINO="docs/evidencias/$NOME"

METRICAS=ncloc,files,functions,statements,comment_lines_density
METRICAS+=,code_smells,sqale_index,sqale_debt_ratio,sqale_rating
METRICAS+=,bugs,reliability_rating,vulnerabilities,security_rating,security_hotspots
METRICAS+=,complexity,cognitive_complexity
METRICAS+=,duplicated_lines,duplicated_blocks,duplicated_lines_density
METRICAS+=,coverage,line_coverage,lines_to_cover,uncovered_lines

[[ ! -e "$DESTINO" ]] || { echo "$DESTINO já existe; uma medição salva não é substituída" >&2; exit 1; }

sonar() { curl -fsS "$API/$1"; }

execucao="$(gh run view "$EXECUCAO" --repo "$REPO" --json databaseId,headSha,headBranch,event,conclusion,createdAt,url)"
commit="$(jq -r .headSha <<<"$execucao")"
analise="$(sonar "project_analyses/search?project=$PROJETO&ps=1" | jq '.analyses[0]')"
revisao="$(jq -r .revision <<<"$analise")"
[[ "$commit" == "$revisao" ]] || { echo "a execução é do commit $commit, mas a análise do Sonar é de $revisao" >&2; exit 1; }

temporario="$(mktemp -d)"
# Só os artefatos da medição; a execução também guarda a imagem, que é grande.
gh run download "$EXECUCAO" --repo "$REPO" --dir "$temporario" --name golangci-medicao --name cobertura

mkdir -p "$DESTINO"
sonar "measures/component?component=$PROJETO&metricKeys=$METRICAS" |
  jq '.component.measures | map({(.metric): .value}) | add' > "$DESTINO/sonar-metricas.json"
# Autor e responsável ficam de fora: não são necessários e o repositório é público.
sonar "issues/search?componentKeys=$PROJETO&resolved=false&ps=500" |
  jq '{total, issues: [.issues[] | {rule, severity, type, component: (.component | sub("^[^:]+:"; "")), line, message, effort}] | sort_by(.component, .line)}' \
  > "$DESTINO/sonar-achados.json"
jq -e '.total == (.issues | length)' "$DESTINO/sonar-achados.json" > /dev/null ||
  { echo "há mais achados do que cabem numa página" >&2; exit 1; }
sonar "hotspots/search?projectKey=$PROJETO&ps=500" |
  jq '{total: .paging.total, hotspots: [.hotspots[] | {ruleKey, securityCategory, vulnerabilityProbability, status, component: (.component | sub("^[^:]+:"; "")), line, message}]}' \
  > "$DESTINO/sonar-hotspots.json"
sonar "qualityprofiles/search?project=$PROJETO&organization=$ORG" |
  jq '[.profiles[] | {language, name, activeRuleCount, rulesUpdatedAt}] | sort_by(.language)' > "$DESTINO/sonar-perfis.json"

jq '[.Issues[]? | {linter: .FromLinter, texto: .Text, arquivo: .Pos.Filename, linha: .Pos.Line}] | sort_by(.linter, .arquivo, .linha)' \
  "$temporario/golangci-medicao/golangci.json" > "$DESTINO/golangci.json"
go tool cover -func="$temporario/cobertura/coverage.out" > "$DESTINO/cobertura-por-funcao.txt"

jq -n --argjson execucao "$execucao" --argjson analise "$analise" --arg coletadoEm "$(date -u +%FT%TZ)" \
  '{coletadoEm: $coletadoEm, execucao: $execucao, analiseSonar: ($analise | {key, date, projectVersion, revision})}' \
  > "$DESTINO/origem.json"

echo "medição salva em $DESTINO (commit $commit)"
