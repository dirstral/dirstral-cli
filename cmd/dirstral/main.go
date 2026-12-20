// Command dirstral preserves the original executable name and usage text.
package main

import (
	"fmt"
	"os"

	"github.com/elsefind/elsefind-cli/internal/app"
)

func main() {
	if err := app.Execute("dirstral"); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
