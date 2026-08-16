// Command thaw explains Flutter/Dart dependency upgrade conflicts, finds a
// small fix verified by the real Dart resolver, and applies it safely with
// undo support.
package main

import (
	"os"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
