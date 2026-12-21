// Command scaleseed fills a Xhaos database with a large, made-up workspace
// (see package scaleseed) so the first page load can be measured at the
// live server's size. Stop the server first; point it at a throwaway
// database, never the live one.
//
//	go run ./cmd/scaleseed -db /tmp/x/xhaos.db -workspace <id> [-small]
package main

import (
	"flag"
	"fmt"
	"log"

	"github.com/devark28/xhaos/app/scaleseed"
	"github.com/devark28/xhaos/app/sqlitedb"
)

func main() {
	dbPath := flag.String("db", "", "database to fill (a throwaway one, already created by a server run)")
	ws := flag.String("workspace", "", "workspace id (see the workspaces table)")
	small := flag.Bool("small", false, "a small workspace instead of the live server's size")
	flag.Parse()
	if *dbPath == "" || *ws == "" {
		log.Fatal("-db and -workspace are required")
	}
	db, err := sqlitedb.Open(*dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	sc := scaleseed.Default()
	if *small {
		sc = scaleseed.Small()
	}
	summary, err := scaleseed.Seed(db, *ws, sc)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(summary)
}
