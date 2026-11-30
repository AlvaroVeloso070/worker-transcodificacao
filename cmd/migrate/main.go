// Command migrate aplica as migrations do goose e termina. Roda num
// container próprio, antes do worker, e não dentro dele: várias réplicas
// tentariam migrar o banco ao mesmo tempo.
package main

import (
	"database/sql"
	"log"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/AlvaroVeloso070/worker-transcodificacao/db/migrations"
)

func main() {
	dbURL := os.Getenv("WORKER_DATABASE_URL")
	if dbURL == "" {
		log.Fatal("missing required environment variable: WORKER_DATABASE_URL")
	}

	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		log.Fatalf("open database: %v", err)
	}
	defer func() { _ = db.Close() }()

	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("set dialect: %v", err)
	}

	if err := goose.Up(db, "."); err != nil {
		log.Fatalf("migrate up: %v", err)
	}

	log.Println("migrations applied")
}
