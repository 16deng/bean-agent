// Command export-month reads ledger CSV from stdin and writes one month to stdout.
package main

import (
	"fmt"
	"os"

	"github.com/16deng/bean-agent/examples/ledger"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: export-month YYYY-MM < transactions.csv")
		os.Exit(2)
	}
	if err := ledger.ExportMonth(os.Stdout, os.Stdin, os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
