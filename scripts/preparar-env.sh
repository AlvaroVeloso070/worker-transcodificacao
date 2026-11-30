#!/usr/bin/env bash
# Cria o .env com credenciais aleatórias para o ambiente local do Compose.
#
# Um .env que já existe nunca é alterado: o banco guarda a senha com que foi
# criado e deixaria de aceitar a conexão com uma senha nova.
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077

existe() { [[ -e .env || -L .env ]]; }
manter() {
  echo "O .env já existe e não foi alterado. Ele precisa definir LOCAL_POSTGRES_PASSWORD, LOCAL_STORAGE_ACCESS_KEY e LOCAL_STORAGE_SECRET_KEY."
  exit 0
}
falhar() { echo "FALHOU: $1" >&2; exit 1; }

# aleatorio N: N bytes em hexadecimal, que não precisa de escape numa URL.
aleatorio() {
  local valor
  valor="$(od -An -v -tx1 -N "$1" /dev/urandom | tr -d ' \n')"
  [[ "$valor" =~ ^[0-9a-f]+$ && ${#valor} -eq $(($1 * 2)) ]] || return 1
  printf '%s' "$valor"
}

if existe; then manter; fi

senha="$(aleatorio 20)" || falhar "não foi possível gerar a senha do banco"
# 20 e 40 caracteres, os tamanhos mais comuns em chaves S3.
chave="$(aleatorio 10)" || falhar "não foi possível gerar a chave de acesso"
segredo="$(aleatorio 20)" || falhar "não foi possível gerar a chave secreta"

temporario="$(mktemp .env.tmp.XXXXXX)"
trap 'rm -f "$temporario"' EXIT
printf 'LOCAL_POSTGRES_PASSWORD=%s\nLOCAL_STORAGE_ACCESS_KEY=%s\nLOCAL_STORAGE_SECRET_KEY=%s\n' \
  "$senha" "$chave" "$segredo" > "$temporario"

# O `ln` só cria o .env depois de o conteúdo estar completo e, ao contrário do
# `mv`, falha se outro processo já o tiver criado.
if ! ln "$temporario" .env 2> /dev/null; then
  if existe; then manter; fi
  falhar "não foi possível criar o .env; confira se esta pasta permite gravação e hard links"
fi
echo "O .env foi criado com credenciais aleatórias para o ambiente local."
