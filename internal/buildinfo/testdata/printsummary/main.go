// Command printsummary prints buildinfo.Summary for the link-flag test.
package main

import (
	"fmt"

	"go.kenn.io/benchdb/internal/buildinfo"
)

func main() {
	fmt.Print(buildinfo.Summary())
}
