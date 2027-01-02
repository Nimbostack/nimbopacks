// Command site writes the GitHub Pages site as static HTML.
//
//	go run ./site -o dist/site
//
// Examples are read from samples/ and site/examples/ when the site is built,
// so a page cannot show a file that differs from the one in the repository.
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	root := flag.String("root", ".", "repository root")
	out := flag.String("o", "dist/site", "output directory; existing files are overwritten")
	flag.Parse()

	if err := Build(*root, *out); err != nil {
		fmt.Fprintln(os.Stderr, "site:", err)
		os.Exit(1)
	}
	fmt.Println("Site written to", *out)
}
