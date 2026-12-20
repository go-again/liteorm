package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"liteorm.org/cmd/sqlc-gen-liteorm/plugin"
)

// TestProcessPluginRoundtrip exercises the exact contract sqlc uses: build the
// plugin binary, write a serialized GenerateRequest to its stdin, and decode the
// GenerateResponse from its stdout.
func TestProcessPluginRoundtrip(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sqlc-gen-liteorm")
	if runtime.GOOS == "windows" {
		bin += ".exe" // go build appends .exe on Windows; exec needs the same path
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build plugin: %v\n%s", err, out)
	}

	req := &plugin.GenerateRequest{
		Queries: []*plugin.Query{
			{Name: "Ping", Cmd: ":one", Text: "SELECT 1", Columns: []*plugin.Column{col("one", "integer", true)}},
		},
	}
	in, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run plugin: %v\nstderr: %s", err, stderr.String())
	}

	var resp plugin.GenerateResponse
	if err := proto.Unmarshal(out, &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.GetFiles()) != 1 {
		t.Fatalf("expected 1 file, got %d", len(resp.GetFiles()))
	}
	if !bytes.Contains(resp.GetFiles()[0].GetContents(), []byte("func Ping(")) {
		t.Errorf("response missing the generated Ping func:\n%s", resp.GetFiles()[0].GetContents())
	}
}

// TestProcessPluginErrorPrefix: a failing request exits non-zero and reports
// the error on stderr with the command name once.
func TestProcessPluginErrorPrefix(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sqlc-gen-liteorm")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build plugin: %v\n%s", err, out)
	}
	req := &plugin.GenerateRequest{
		Queries: []*plugin.Query{
			{Name: "ListPairs", Cmd: ":many", Text: "SELECT a.id, b.id FROM a JOIN b ON b.a_id = a.id",
				Columns: []*plugin.Column{col("id", "bigint", true), col("id", "bigint", true)}},
		},
	}
	in, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		t.Fatal("plugin succeeded with a duplicate result column")
	}
	if msg := stderr.String(); !strings.HasPrefix(msg, "sqlc-gen-liteorm: query ListPairs") || strings.Count(msg, "sqlc-gen-liteorm:") != 1 {
		t.Errorf("stderr = %q, want one sqlc-gen-liteorm prefix", msg)
	}
}
