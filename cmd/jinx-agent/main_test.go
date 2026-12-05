package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckConfigWithExample(t *testing.T) {
	examplePath := filepath.Join("..", "..", "configs", "agent.example.json")
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-check-config", "-config", examplePath}, &out); err != nil {
		t.Fatalf("check-config failed: %v", err)
	}
	if !strings.Contains(out.String(), "configuration valid") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

func TestCheckConfigWithFileMemoryExample(t *testing.T) {
	examplePath := filepath.Join("..", "..", "configs", "agent.file-memory.example.json")
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-check-config", "-config", examplePath}, &out); err != nil {
		t.Fatalf("check-config failed: %v", err)
	}
	if !strings.Contains(out.String(), "configuration valid") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

func TestVersionFlag(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"-version"}, &out); err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if !strings.Contains(out.String(), "jinx-agent version=") {
		t.Fatalf("unexpected version output: %q", out.String())
	}
}
