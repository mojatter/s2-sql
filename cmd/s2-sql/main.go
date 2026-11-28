// Command s2-sql runs s2-server on a SQL database.
package main

import (
	"fmt"
	"log"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib" // Register the pgx driver
	_ "modernc.org/sqlite"             // Register the sqlite driver

	_ "github.com/mojatter/s2-sql" // Register the sql storage
	_ "github.com/mojatter/s2/fs"  // Register FS storage

	_ "github.com/mojatter/s2/server/handlers/console"
	_ "github.com/mojatter/s2/server/handlers/console/buckets"
	_ "github.com/mojatter/s2/server/handlers/console/buckets/objects"
	_ "github.com/mojatter/s2/server/handlers/s3api"
)

const usage = `s2-sql runs s2-server on a SQL database.

Usage:
  s2-sql server [flags]   run s2-server on SQLite or PostgreSQL; see "s2-sql server -h"
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch cmd := os.Args[1]; cmd {
	case "server":
		err = runServer(os.Args[2:])
	case "-h", "--help", "help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "s2-sql: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}
