// live-mcp-client drives an explicitly selected server over real MCP stdio.
// It performs no tool calls unless requested on stdin.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type command struct {
	ID        string         `json:"id"`
	Method    string         `json:"method"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	binary := flag.String("server", "", "Server executable (required)")
	config := flag.String("config", "", "Trusted server configuration (required)")
	level := flag.String("access-level", "admin", "Server access ceiling")
	flag.Parse()
	if *binary == "" || *config == "" {
		return fmt.Errorf("--server and --config are required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	// #nosec G204 -- Standalone test client: the local operator selects the server before reading MCP input; no shell or tool-supplied command is used.
	proc := exec.Command(*binary, "--config", *config, "--access-level", *level)
	proc.Stderr = os.Stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "aks-mcp-live-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: proc}, nil)
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var in command
		var result any
		err := json.Unmarshal(scanner.Bytes(), &in)
		if err == nil {
			callCtx, done := context.WithTimeout(ctx, 90*time.Second)
			switch in.Method {
			case "tools/list":
				list := &mcp.ListToolsResult{Tools: []*mcp.Tool{}}
				params := &mcp.ListToolsParams{}
				for {
					var page *mcp.ListToolsResult
					page, err = session.ListTools(callCtx, params)
					if err != nil {
						break
					}
					list.Tools = append(list.Tools, page.Tools...)
					if page.NextCursor == "" {
						break
					}
					params.Cursor = page.NextCursor
				}
				result = list
			case "tools/call":
				result, err = session.CallTool(callCtx, &mcp.CallToolParams{Name: in.Name, Arguments: in.Arguments})
			default:
				err = fmt.Errorf("unsupported method %q", in.Method)
			}
			done()
		}
		out := map[string]any{"id": in.ID, "result": result}
		if err != nil {
			out["error"] = err.Error()
		}
		if err := encoder.Encode(out); err != nil {
			return err
		}
	}
	return scanner.Err()
}
