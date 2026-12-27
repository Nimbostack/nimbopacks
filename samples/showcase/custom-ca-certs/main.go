// Tiny HTTP server used as a stand-in for a real app while you explore
// the custom CA certificate workflow. The interesting part of this sample
// is the nimpack.yaml + the README — not the Go code.
package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	addr := ":" + envOr("PORT", "8080")

	http.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "custom-ca-certs showcase — see samples/showcase/custom-ca-certs/README.md")
	})

	log.Printf("listening on %s", addr)
	srv := &http.Server{
		Addr:              addr,
		ReadHeaderTimeout: 10 * time.Second, // bounds slow-header (slowloris) clients
	}
	log.Fatal(srv.ListenAndServe())
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
