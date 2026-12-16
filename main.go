package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/gpnaslund/gcp-tui/internal/cli"
)

func main() {
	err := cli.Execute()
	if err == nil {
		return
	}
	// `run` hands back the script's own exit code; the script already said why.
	var exit cli.ExitCodeError
	if errors.As(err, &exit) {
		os.Exit(exit.Code)
	}
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
