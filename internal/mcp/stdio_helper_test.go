package mcp

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpTestStdioServerEnv marks a test-binary invocation as the fake stdio MCP
// server for CT-004. The name deliberately avoids the scrubbed prefixes
// (HAKASE_, AWS_, GITHUB_, OPENAI_, PYTHON*) so buildMCPChildEnv passes it.
const mcpTestStdioServerEnv = "MCP_TEST_STDIO_SERVER"

// TestMain is the package's single TestMain. In helper mode (env marker set)
// the test binary itself runs a stdio MCP server and exits; otherwise normal
// tests run.
func TestMain(m *testing.M) {
	if os.Getenv(mcpTestStdioServerEnv) == "1" {
		runTestStdioServer()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runTestStdioServer serves the shared hang/echo test tools over stdio. Only
// MCP protocol traffic goes to stdout; diagnostics go to stderr.
func runTestStdioServer() {
	srv := mcp.NewServer(&mcp.Implementation{Name: "hakase-test-stdio", Version: "0"}, nil)
	addTimeoutTestTools(srv, nil)
	if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}
