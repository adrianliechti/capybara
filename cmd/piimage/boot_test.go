package main

import (
	"bytes"
	"os"
	"testing"
)

// The firmware must enter the shell even on a fresh card with no script.
func TestStandaloneConfig(t *testing.T) {
	cfg, err := os.ReadFile("../../kernel/pi/pi5/config.txt")
	if err != nil {
		t.Fatal(err)
	}
	cfg = bytes.ReplaceAll(cfg, []byte("\r\n"), []byte("\n"))
	if !bytes.Contains(cfg, []byte("kernel="+kernelName+"\n")) || bytes.Contains(cfg, []byte("ramfs")) || bytes.Contains(cfg, []byte("run.txt")) {
		t.Fatalf("unexpected config: %s", cfg)
	}
}
