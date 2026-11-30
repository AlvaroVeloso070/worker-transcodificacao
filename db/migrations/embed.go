// Package migrations embute os arquivos do goose para que o comando migrate
// e os testes apliquem exatamente o mesmo SQL.
package migrations

import "embed"

// FS contém as migrations SQL.
//
//go:embed *.sql
var FS embed.FS
