package mcpserver

import (
	"os"
	"testing"

	"github.com/Coop25/eve-mcp/internal/store"
)

func TestMain(m *testing.M) {
	store.FastForTests = true
	os.Exit(m.Run())
}
