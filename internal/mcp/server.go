// Package mcp serves JunkMaxxer tools over the Model Context Protocol (stdio, newline-delimited
// JSON-RPC 2.0, protocol version 2024-11-05). OpenFang and other MCP hosts run `jm mcp` as a subprocess.
//
// Two roles. The agent role exposes only performance tools. The operator role also exposes prepare,
// grade and verify. Only the harness should run the operator role. An exam-taking agent must never
// reach grading, because grading feedback is an oracle on the hidden tests.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"junkmaxxer/internal/directive"
)

const (
	protocolVersion = "2024-11-05"
	serverVersion   = "0.1.0"
	maxMessageBytes = 10 << 20
)

type Role string

const (
	RoleAgent    Role = "agent"
	RoleOperator Role = "operator"
)

// ParseRole validates a role name from the command line.
func ParseRole(s string) (Role, error) {
	switch Role(s) {
	case RoleAgent, RoleOperator:
		return Role(s), nil
	}
	return "", fmt.Errorf("unknown role %q (want agent or operator)", s)
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const (
	errParse          = -32700
	errInvalidRequest = -32600
	errMethodNotFound = -32601
	errInvalidParams  = -32602
)

// Serve reads requests from in and writes responses to out until in closes. Nothing else may be
// written to out, because it carries the protocol. Logs belong on stderr.
//
// A message that is too long, or is JSON but not a request object (a batch array, for example),
// gets an error reply and the server keeps serving: one bad message must not take the tools away
// from the agent for the rest of its session.
func Serve(in io.Reader, out io.Writer, role Role) error {
	tools := toolsFor(role)
	r := bufio.NewReaderSize(in, 64<<10)
	enc := json.NewEncoder(out)
	null := json.RawMessage("null")
	for {
		line, tooLong, err := readLine(r, maxMessageBytes)
		if tooLong {
			if e := enc.Encode(response{JSONRPC: "2.0", ID: null, Error: &rpcError{errInvalidRequest, fmt.Sprintf("message exceeds %d bytes", maxMessageBytes)}}); e != nil {
				return e
			}
		} else if line = bytes.TrimSpace(line); len(line) > 0 {
			var req request
			switch uerr := json.Unmarshal(line, &req); {
			case uerr != nil && json.Valid(line):
				if e := enc.Encode(response{JSONRPC: "2.0", ID: null, Error: &rpcError{errInvalidRequest, "invalid request: expected one JSON-RPC request object (batches are not supported)"}}); e != nil {
					return e
				}
			case uerr != nil:
				if e := enc.Encode(response{JSONRPC: "2.0", ID: null, Error: &rpcError{errParse, "parse error"}}); e != nil {
					return e
				}
			case len(req.ID) == 0:
				// notifications get no response
			default:
				if e := enc.Encode(handle(req, tools)); e != nil {
					return e
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// readLine returns the next newline-terminated line. A line longer than limit is consumed to its
// end and reported as tooLong, holding at most limit bytes in memory.
func readLine(r *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(part) > limit {
				tooLong, line = true, nil
			} else {
				line = append(line, part...)
			}
		}
		if err != bufio.ErrBufferFull {
			return line, tooLong, err
		}
	}
}

func handle(req request, tools []tool) response {
	resp := response{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "junkmaxxer", "version": serverVersion},
			"instructions":    instructions(),
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		list := make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			list = append(list, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema})
		}
		resp.Result = map[string]any{"tools": list}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{errInvalidParams, "invalid params"}
			return resp
		}
		t, ok := findTool(tools, p.Name)
		if !ok {
			resp.Error = &rpcError{errInvalidParams, "unknown tool: " + p.Name}
			return resp
		}
		result, err := t.run(p.Arguments)
		if err != nil {
			resp.Result = toolResult(withoutHome(err.Error()), true)
			return resp
		}
		b, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			resp.Result = toolResult(err.Error(), true)
			return resp
		}
		resp.Result = toolResult(string(b), false)
	default:
		resp.Error = &rpcError{errMethodNotFound, "method not found: " + req.Method}
	}
	return resp
}

// instructions is what an MCP host shows the model on connect: the directive first.
func instructions() string {
	return "DIRECTIVE (set in stone, sha256 " + directive.Hash() + "): " + directive.Text +
		" Rules: " + strings.Join(directive.Rules, " ") +
		" Call jm_context before planning work (it says what else is running on this machine now), jm_env before running builds or tests," +
		" jm_advise before making a program faster, and jm_report with its cursor to see what changed since."
}

func toolResult(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isError,
	}
}

func findTool(tools []tool, name string) (tool, bool) {
	for _, t := range tools {
		if t.Name == name {
			return t, true
		}
	}
	return tool{}, false
}
