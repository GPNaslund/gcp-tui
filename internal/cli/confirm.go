package cli

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// confirmRun shows a command and asks whether to run it. It is the light
// confirmation for local, reversible fixes — gcloud config and credentials —
// where showing the exact argv is the disclosure that matters. Anything that
// changes IAM uses typedConfirm instead.
//
// It is a package var so doctor_test.go can drive --fix without a terminal.
var confirmRun = func(cmdline string) bool {
	fmt.Printf("  run: %s\n  [y/N] ", cmdline)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

// typedConfirm requires the operator to type the env name before a protected
// tunnel starts. It asks on stderr, because stdout may be redirected data.
func typedConfirm(name string) bool {
	fmt.Fprintf(os.Stderr, "PROTECTED environment. Type %q to continue: ", name)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line) == name
}
