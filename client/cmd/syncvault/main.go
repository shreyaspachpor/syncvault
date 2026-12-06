// Command syncvault is the desktop sync client.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "usage: syncvault <login|start|status|pause|resume|conflicts|logout>")
	fmt.Fprintln(os.Stderr, "not implemented until CP6")
	os.Exit(2)
}
