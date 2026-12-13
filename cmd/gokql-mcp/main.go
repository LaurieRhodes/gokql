// gokql-mcp is an MCP server with one tool, gokql_query, that runs KQL
// against named gokql databases (memory scopes) and returns gokql's
// JSON reply.
//
// The databases come from a gokql.yaml file in the usual format: its
// databases list gives each a name and an absolute path, and readonly:
// true on an entry (or at the top level) makes every call to it
// read-only whatever the caller asks. Nothing is discovered from the
// filesystem, so a scope is reachable only by being listed.
//
// Each call starts its own gokql process with the request written to
// that process's stdin as JSON and a timeout. No shell is involved, no
// state is shared between calls or clients, and the database's own
// gokql.yaml still loads, so database('alias') queries work as usual.
//
// Flags (environment variable in brackets):
//
//	-config  [GOKQL_MCP_CONFIG] gokql.yaml listing the databases (required)
//	-gokql   [GOKQL_BIN]        gokql binary; default: gokql beside this
//	                            program, else gokql on PATH
//	-timeout [GOKQL_TIMEOUT]    seconds per call (default 60)
//	-maxkb   [GOKQL_MAXKB]      largest reply returned, KB (default 256)
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/LaurieRhodes/gokql/internal/mcp"
	"github.com/LaurieRhodes/gokql/pkg/config"
)

// version is set by release builds with -ldflags "-X main.version=<tag>".
var version = "0.2.0"

type database struct {
	path     string
	readOnly bool
}

type service struct {
	bin     string
	dbs     map[string]database // keyed by lower-case name
	names   []string            // as written in the config, sorted
	timeout time.Duration
	maxKB   int
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// defaultBinary is gokql beside this executable, else gokql on PATH.
func defaultBinary() string {
	if self, err := os.Executable(); err == nil {
		sib := filepath.Join(filepath.Dir(self), "gokql")
		if st, err := os.Stat(sib); err == nil && !st.IsDir() {
			return sib
		}
	}
	if p, err := exec.LookPath("gokql"); err == nil {
		return p
	}
	return "gokql"
}

// newService loads the database list from a gokql.yaml file.
func newService(configPath, bin string, timeout time.Duration, maxKB int) (*service, error) {
	f, err := config.LoadFile(configPath)
	if err != nil {
		return nil, err
	}
	if len(f.Databases) == 0 {
		return nil, fmt.Errorf("%s lists no databases", configPath)
	}
	s := &service{bin: bin, dbs: map[string]database{}, timeout: timeout, maxKB: maxKB}
	for _, d := range f.Databases {
		if st, err := os.Stat(d.Path); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("%s: database %q: %s is not a directory", configPath, d.Name, d.Path)
		}
		s.dbs[strings.ToLower(d.Name)] = database{path: d.Path, readOnly: d.ReadOnly || f.ReadOnly}
		s.names = append(s.names, d.Name)
	}
	sort.Strings(s.names)
	return s, nil
}

type queryArgs struct {
	Scope    string          `json:"scope"`
	Csl      json.RawMessage `json:"csl"`
	Readonly bool            `json:"readonly"`
}

// commands accepts csl as one string or an array of strings.
func (a queryArgs) commands() ([]string, error) {
	var one string
	if err := json.Unmarshal(a.Csl, &one); err == nil {
		if strings.TrimSpace(one) == "" {
			return nil, errors.New("csl is empty")
		}
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(a.Csl, &many); err != nil || len(many) == 0 {
		return nil, errors.New("csl must be a command string or a non-empty array of command strings")
	}
	for i, c := range many {
		if strings.TrimSpace(c) == "" {
			return nil, fmt.Errorf("csl[%d] is empty", i)
		}
	}
	return many, nil
}

// run executes the commands in one gokql process. It returns gokql's
// reply and whether the call counts as an error: every command failed,
// or the call could not run at all.
func (s *service) run(ctx context.Context, a queryArgs) (string, bool, error) {
	db, ok := s.dbs[strings.ToLower(a.Scope)]
	if !ok {
		return "", true, fmt.Errorf("unknown scope %q; scopes: %s", a.Scope, strings.Join(s.names, ", "))
	}
	cmds, err := a.commands()
	if err != nil {
		return "", true, err
	}
	var req []byte
	if len(cmds) == 1 {
		req, _ = json.Marshal(map[string]string{"csl": cmds[0]})
	} else {
		list := make([]map[string]string, len(cmds))
		for i, c := range cmds {
			list[i] = map[string]string{"csl": c}
		}
		req, _ = json.Marshal(list)
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	argv := []string{"-db", db.path, "-no-rc"}
	if db.readOnly || a.Readonly {
		argv = append(argv, "-readonly")
	}
	cmd := exec.CommandContext(ctx, s.bin, argv...)
	cmd.Stdin = bytes.NewReader(req)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return "", true, fmt.Errorf("gokql did not finish within %s", s.timeout)
	}
	out := strings.TrimSpace(stdout.String())
	if out == "" {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		return "", true, fmt.Errorf("gokql returned no reply (%s): %s", s.bin, msg)
	}
	if len(out) > s.maxKB*1024 {
		return "", true, fmt.Errorf("reply is %d KB, over the %d KB limit; narrow it with project, take or summarize", len(out)/1024, s.maxKB)
	}
	// gokql exits 1 when any command failed; each entry says which.
	return out, runErr != nil && allFailed(out), nil
}

// allFailed reports whether every entry in gokql's reply has ok false.
func allFailed(out string) bool {
	type reply struct {
		OK bool `json:"ok"`
	}
	var many []reply
	if json.Unmarshal([]byte(out), &many) == nil && len(many) > 0 {
		for _, r := range many {
			if r.OK {
				return false
			}
		}
		return true
	}
	var one reply
	if json.Unmarshal([]byte(out), &one) == nil {
		return !one.OK
	}
	return true
}

var toolSchema = map[string]interface{}{
	"type": "object",
	"properties": map[string]interface{}{
		"scope": map[string]interface{}{"type": "string", "description": "Database name from the server's gokql.yaml"},
		"csl": map[string]interface{}{
			"description": "A KQL query or control command, or an array of them run in order",
			"anyOf": []interface{}{
				map[string]interface{}{"type": "string"},
				map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
			},
		},
		"readonly": map[string]interface{}{"type": "boolean", "description": "Open the scope read-only"},
	},
	"required": []string{"scope", "csl"},
}

const toolDescription = "Run KQL against a gokql memory scope. Returns JSON per command: ok, error, elapsedMs, tables (typed columns, rows keyed by column), and rowsAppended for writes. No shell quoting: pass the command text as is."

// callTool handles one tools/call request.
func (s *service) callTool(params json.RawMessage) (json.RawMessage, error) {
	var req mcp.CallToolRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, fmt.Errorf("invalid call parameters: %w", err)
	}
	if req.Name != "gokql_query" {
		return toolReply(fmt.Sprintf("Error: unknown tool %q", req.Name), true)
	}
	var a queryArgs
	raw, _ := json.Marshal(req.Arguments)
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolReply("Error: invalid arguments: "+err.Error(), true)
	}
	out, isErr, err := s.run(context.Background(), a)
	if err != nil {
		return toolReply("Error: "+err.Error(), true)
	}
	return toolReply(out, isErr)
}

func toolReply(text string, isErr bool) (json.RawMessage, error) {
	return json.Marshal(mcp.CallToolResponse{Content: []mcp.ContentItem{{Type: "text", Text: text}}, IsError: isErr})
}

func main() {
	timeout, _ := strconv.Atoi(envOr("GOKQL_TIMEOUT", "60"))
	maxKB, _ := strconv.Atoi(envOr("GOKQL_MAXKB", "256"))
	configPath := flag.String("config", envOr("GOKQL_MCP_CONFIG", ""), "gokql.yaml listing the databases")
	bin := flag.String("gokql", envOr("GOKQL_BIN", ""), "gokql binary (default: beside this program, else on PATH)")
	t := flag.Int("timeout", timeout, "seconds per call")
	m := flag.Int("maxkb", maxKB, "largest reply in KB")
	flag.Parse()
	if *configPath == "" {
		fmt.Fprintln(os.Stderr, "gokql-mcp: set -config (or GOKQL_MCP_CONFIG) to a gokql.yaml listing the databases")
		os.Exit(2)
	}
	if *bin == "" {
		*bin = defaultBinary()
	}
	s, err := newService(*configPath, *bin, time.Duration(*t)*time.Second, *m)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gokql-mcp: %v\n", err)
		os.Exit(2)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sig; os.Exit(0) }()

	server := mcp.NewServer(
		mcp.ServerInfo{Name: "gokql-mcp", Version: version},
		mcp.ServerConfig{Capabilities: mcp.ServerCapabilities{Tools: map[string]interface{}{"list": true, "call": true}}},
	)
	schema, _ := json.Marshal(toolSchema)
	server.SetRequestHandler("tools/list", func(string, json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(mcp.ListToolsResponse{Tools: []mcp.Tool{{Name: "gokql_query", Description: toolDescription, InputSchema: schema}}})
	})
	server.SetRequestHandler("tools/call", func(_ string, params json.RawMessage) (json.RawMessage, error) {
		return s.callTool(params)
	})
	server.SetNotificationHandler("notifications/cancelled", func(json.RawMessage) {})

	fmt.Fprintf(os.Stderr, "gokql-mcp v%s: gokql %s, %d databases from %s, timeout %s\n", version, *bin, len(s.names), *configPath, s.timeout)
	if err := server.Connect(mcp.NewStdioTransport()); err != nil {
		fmt.Fprintf(os.Stderr, "gokql-mcp: %v\n", err)
		os.Exit(1)
	}
	select {}
}
