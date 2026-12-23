// Command agent-schema writes the operator migration to stdout. No DB access.
package main

import (
	"fmt"
	"github.com/narrate-it/prosody/backend/host/agent"
	"log"
)

func main() {
	sql, err := agent.InstallSQL()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(sql)
}
