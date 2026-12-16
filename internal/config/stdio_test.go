package config

import "testing"

func TestStdioOffByDefault(t *testing.T) {
	c, err := loadWith(t, map[string]string{"MERCURY_MCP_STDIO": "", "MERCURY_MCP_STDIO_COMMANDS": "/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	if c.MCPStdio || len(c.MCPStdioCommands) != 0 {
		t.Fatalf("local servers on without MERCURY_MCP_STDIO: %+v", c.MCPStdioCommands)
	}
}

func TestStdioNeedsAllowList(t *testing.T) {
	if _, err := loadWith(t, map[string]string{"MERCURY_MCP_STDIO": "true", "MERCURY_MCP_STDIO_COMMANDS": ""}); err == nil {
		t.Fatal("on with an empty list")
	}
	if _, err := loadWith(t, map[string]string{"MERCURY_MCP_STDIO": "true", "MERCURY_MCP_STDIO_COMMANDS": "bin/tool"}); err == nil {
		t.Fatal("a relative path accepted")
	}
	c, err := loadWith(t, map[string]string{"MERCURY_MCP_STDIO": "true", "MERCURY_MCP_STDIO_COMMANDS": " npx , /usr/local/bin/my-server ,", "MERCURY_MCP_STDIO_MAX": "3"})
	if err != nil {
		t.Fatal(err)
	}
	if !c.MCPStdio || len(c.MCPStdioCommands) != 2 || c.MCPStdioCommands[0] != "npx" || c.MCPStdioMax != 3 {
		t.Fatalf("%+v", c)
	}
}
