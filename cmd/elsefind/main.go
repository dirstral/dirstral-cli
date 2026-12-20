package main

import (
	"fmt"
	"os"

	"github.com/elsefind/elsefind-cli/internal/app"
)

func main() {
	if err := app.Execute("elsefind"); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
