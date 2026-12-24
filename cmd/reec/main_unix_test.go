//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func bigSearchPayload() []byte {
	trials := make([]map[string]any, 200)
	long := strings.Repeat("Ensayo clínico multicéntrico de larga duración ", 20)
	for i := range trials {
		trials[i] = map[string]any{
			"euct":       fmt.Sprintf("2024-%06d-40-00", i+1),
			"id":         i + 1,
			"title":      long,
			"indication": long,
			"relevance":  "alta",
			"rank":       i + 1,
		}
	}
	payload := map[string]any{
		"processing_time_seconds": 0.1,
		"query":                   "melanoma",
		"total_results":           200,
		"trials":                  trials,
	}
	b, _ := json.Marshal(payload)
	return b
}

func TestMainSIGPIPEExitsOneAndSIGTERMUnblocksStalledPipes(t *testing.T) {
	bin := buildTestBinary(t)

	t.Run("closed stdout pipe exits 1 instead of SIGPIPE", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		_ = r.Close()
		defer w.Close()

		cmd := exec.Command(bin, "version")
		cmd.Stdout = w
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err = cmd.Run()
		var exitErr *exec.ExitError
		if !errorAsExit(err, &exitErr) {
			t.Fatalf("expected ExitError on closed stdout pipe, got %v", err)
		}
		ws := exitErr.Sys().(syscall.WaitStatus)
		if ws.Signaled() {
			t.Fatalf("process died by signal %v instead of exiting 1 via EPIPE", ws.Signal())
		}
		if exitErr.ExitCode() != 1 {
			t.Fatalf("expected exit code 1, got %d (stderr=%s)", exitErr.ExitCode(), stderr.String())
		}
		if !strings.Contains(stderr.String(), `"error"`) {
			t.Fatalf("expected JSON error envelope on stderr, got %q", stderr.String())
		}
	})

	t.Run("SIGTERM terminates CLI promptly when stdout pipe is full and unread", func(t *testing.T) {
		payload := bigSearchPayload()
		served := make(chan struct{})
		var servedOnce sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/reec/arise/search" {
				_, _ = w.Write(payload)
				servedOnce.Do(func() { close(served) })
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		defer pr.Close()

		// Pre-fill the stdout pipe buffer so the very first write from the child deterministically stalls.
		fd := int(pw.Fd())
		if err := syscall.SetNonblock(fd, true); err != nil {
			_ = pw.Close()
			t.Fatalf("SetNonblock: %v", err)
		}
		chunk := bytes.Repeat([]byte("Y"), 4096)
		for {
			_, werr := syscall.Write(fd, chunk)
			if werr != nil {
				break
			}
		}
		if err := syscall.SetNonblock(fd, false); err != nil {
			_ = pw.Close()
			t.Fatalf("SetNonblock(false): %v", err)
		}

		cmd := exec.Command(bin, "search", "--limit", "200", "melanoma")
		cmd.Env = append(os.Environ(), "REEC_BASE_URL="+srv.URL)
		cmd.Stdout = pw
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			_ = pw.Close()
			t.Fatalf("cmd.Start: %v", err)
		}
		_ = pw.Close()

		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()

		select {
		case <-served:
		case earlyErr := <-done:
			t.Fatalf("process exited before fetching search payload: err=%v stderr=%s", earlyErr, stderr.String())
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("child never fetched search payload from loopback server")
		}
		time.Sleep(150 * time.Millisecond)

		select {
		case earlyErr := <-done:
			t.Fatalf("process exited before SIGTERM (stdout pipe was not stalled): err=%v stderr=%s", earlyErr, stderr.String())
		default:
		}

		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal SIGTERM: %v", err)
		}

		select {
		case waitErr := <-done:
			var exitErr *exec.ExitError
			if !errorAsExit(waitErr, &exitErr) {
				t.Fatalf("expected non-zero ExitError after SIGTERM on stalled stdout, got %v", waitErr)
			}
		case <-time.After(1500 * time.Millisecond):
			_ = cmd.Process.Kill()
			t.Fatal("CLI process hung on SIGTERM while stdout pipe was full and unread")
		}
	})

	t.Run("SIGTERM terminates CLI promptly when stderr pipe is full and unread", func(t *testing.T) {
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		defer pr.Close()

		fd := int(pw.Fd())
		if err := syscall.SetNonblock(fd, true); err != nil {
			_ = pw.Close()
			t.Fatalf("SetNonblock: %v", err)
		}
		chunk := bytes.Repeat([]byte("X"), 4096)
		for {
			_, werr := syscall.Write(fd, chunk)
			if werr != nil {
				break
			}
		}
		if err := syscall.SetNonblock(fd, false); err != nil {
			_ = pw.Close()
			t.Fatalf("SetNonblock(false): %v", err)
		}

		cmd := exec.Command(bin, "unknowncmd")
		cmd.Stderr = pw
		if err := cmd.Start(); err != nil {
			_ = pw.Close()
			t.Fatalf("cmd.Start: %v", err)
		}
		_ = pw.Close()

		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()

		time.Sleep(100 * time.Millisecond)
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal SIGTERM: %v", err)
		}

		select {
		case waitErr := <-done:
			var exitErr *exec.ExitError
			if !errorAsExit(waitErr, &exitErr) {
				t.Fatalf("expected non-zero ExitError after SIGTERM on stalled stderr, got %v", waitErr)
			}
		case <-time.After(1500 * time.Millisecond):
			_ = cmd.Process.Kill()
			t.Fatal("CLI process hung on SIGTERM while stderr pipe was full and unread")
		}
	})
}
