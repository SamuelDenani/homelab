// Command sqlite is an app with a real database, for the tests of the copies.
// It is a module of its own so that homelab itself does not depend on SQLite.
package main

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const file = "/data/app.db"

func main() {
	db, err := sql.Open("sqlite", file+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	check(err)
	b, err := os.ReadFile("/version")
	check(err)
	version := string(b)

	switch os.Args[1] {
	case "serve":
		_, err = db.Exec("CREATE TABLE IF NOT EXISTS runs (version TEXT)")
		check(err)
		_, err = db.Exec("INSERT INTO runs VALUES (?)", version)
		check(err)
		if strings.Contains(version, "damages") {
			check(db.Close())
			check(os.WriteFile(file, []byte("not a database anymore, "+version), 0o600))
		}
		if strings.Contains(version, "breaks") {
			os.Exit(1)
		}
		time.Sleep(time.Hour)
	case "rows":
		var state string
		check(db.QueryRow("PRAGMA integrity_check").Scan(&state))
		rows, err := db.Query("SELECT version FROM runs ORDER BY rowid")
		check(err)
		fmt.Print(state)
		for rows.Next() {
			var v string
			check(rows.Scan(&v))
			fmt.Print("; ", v)
		}
		check(rows.Err())
	}
}

func check(err error) {
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}
