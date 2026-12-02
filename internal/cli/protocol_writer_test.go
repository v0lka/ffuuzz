package cli

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"
)

func TestProtocolWriterBoundsStalledPipeAndPreservesOwnership(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	protocol := protocolWriter{writer}
	done := make(chan error, 1)
	go func() { _, err := protocol.Write(bytes.Repeat([]byte("x"), 1<<20)); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal("expected pipe timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow stdio peer retained its writer")
	}
	if err := protocol.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Stat(); err != nil {
		t.Fatal("protocol closed application stdout", err)
	}
}
