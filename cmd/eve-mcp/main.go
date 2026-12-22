// Command eve-mcp syncs EVE Online characters from ESI and serves them over MCP.
package main

import (
	"fmt"
	"os"

	"github.com/Coop25/eve-mcp/internal/config"
)

func main() {
	if _, err := config.Load(os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "eve-mcp:", err)
		os.Exit(1)
	}
}
