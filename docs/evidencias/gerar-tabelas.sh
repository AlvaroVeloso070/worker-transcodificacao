#!/usr/bin/env bash
# Mostra as tabelas do relatório a partir das medições salvas nesta pasta.
#
#   docs/evidencias/gerar-tabelas.sh 1.0.0 apos-testes apos-s2 apos-r2-r7
#
# Precisa de jq. Não altera nenhum arquivo.
set -euo pipefail
cd "$(dirname "$0")"

[[ $# -gt 0 ]] || { echo "informe ao menos uma medição" >&2; exit 1; }
for medicao in "$@"; do
  [[ -d "$medicao" ]] || { echo "a medição $medicao não existe" >&2; exit 1; }
done

cabecalho() {
  local linha="| $1 |" separador="| --- |"
  shift
  for medicao in "$@"; do
    linha+=" \`$medicao\` |"
    separador+=" ---: |"
  done
  printf '%s\n%s\n' "$linha" "$separador"
}

# linha TÍTULO ARQUIVO FILTRO MEDIÇÃO...
linha() {
  local saida="| $1 |" arquivo="$2" filtro="$3"
  shift 3
  for medicao in "$@"; do
    saida+=" $(jq -r "$filtro" "$medicao/$arquivo") |"
  done
  printf '%s\n' "$saida"
}

metrica() {
  local titulo="$1" chave="$2"
  shift 2
  linha "$titulo" sonar-metricas.json ".$chave" "$@"
}

nota() {
  local titulo="$1" chave="$2"
  shift 2
  linha "$titulo" sonar-metricas.json "{\"1.0\":\"A\",\"2.0\":\"B\",\"3.0\":\"C\",\"4.0\":\"D\",\"5.0\":\"E\"}[.$chave]" "$@"
}

# Por mil linhas, com duas casas decimais.
por_mil() {
  linha "$1" sonar-metricas.json "((.$2 | tonumber) / (.ncloc | tonumber) * 100000 | round / 100)" "${@:3}"
}

echo "### Origem"
echo
cabecalho Dado "$@"
linha Commit origem.json '.execucao.headSha[0:7]' "$@"
linha "Execução" origem.json '.execucao.databaseId' "$@"
linha "Análise do Sonar" origem.json '.analiseSonar.date' "$@"
echo
echo "### SonarQube Cloud"
echo
cabecalho Medida "$@"
metrica "Linhas de código" ncloc "$@"
metrica "Funções" functions "$@"
metrica "Code smells" code_smells "$@"
por_mil "Code smells por mil linhas" code_smells "$@"
metrica "Dívida técnica (min)" sqale_index "$@"
por_mil "Dívida técnica por mil linhas (min)" sqale_index "$@"
nota "Manutenibilidade" sqale_rating "$@"
metrica Bugs bugs "$@"
nota Confiabilidade reliability_rating "$@"
metrica Vulnerabilidades vulnerabilities "$@"
nota "Segurança" security_rating "$@"
metrica "Security hotspots" security_hotspots "$@"
metrica "Duplicação (%)" duplicated_lines_density "$@"
metrica "Cobertura (%)" coverage "$@"
metrica "Complexidade cognitiva" cognitive_complexity "$@"
por_mil "Complexidade cognitiva por mil linhas" cognitive_complexity "$@"
metrica "Complexidade ciclomática" complexity "$@"
por_mil "Complexidade ciclomática por mil linhas" complexity "$@"
echo
echo "### Achados do Sonar por regra"
echo
cabecalho Regra "$@"
for medicao in "$@"; do jq -r '.issues[].rule' "$medicao/sonar-achados.json"; done | sort -u |
  while read -r regra; do
    linha "\`$regra\`" sonar-achados.json "[.issues[] | select(.rule == \"$regra\")] | length" "$@"
  done
echo
echo "### golangci-lint"
echo
cabecalho "Verificação" "$@"
for medicao in "$@"; do jq -r '.[].linter' "$medicao/golangci.json"; done | sort -u |
  while read -r linter; do
    linha "\`$linter\`" golangci.json "[.[] | select(.linter == \"$linter\")] | length" "$@"
  done
linha "**Total**" golangci.json length "$@"
echo
echo "### Perfis do Sonar"
echo
primeira="$1"
for medicao in "${@:2}"; do
  if cmp -s <(jq -S . "$primeira/sonar-perfis.json") <(jq -S . "$medicao/sonar-perfis.json"); then
    echo "- \`$medicao\`: perfis iguais aos de \`$primeira\`"
  else
    echo "- \`$medicao\`: **perfis diferentes** dos de \`$primeira\`"
  fi
done
