// Command gen-event-types writes the frontend's event types from the Go event
// structs. Run it from the backend folder after changing an event:
//
//	go run ./cmd/gen-event-types
package main

import (
	"log"
	"os"

	"codritium/backend/internal/events/tsgen"
)

func main() {
	if err := os.WriteFile(tsgen.OutputFile, []byte(tsgen.Generate()), 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("wrote %s", tsgen.OutputFile)
}
