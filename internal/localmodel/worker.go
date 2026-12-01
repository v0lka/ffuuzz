package localmodel

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const WorkerCommand = "__local-model-worker"

type workerRequest struct {
	Args      []string `json:"args"`
	Dir       string   `json:"dir"`
	SocketDir string   `json:"socket_dir"`
}

func newWorkerCommand() (*exec.Cmd, io.WriteCloser, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	command := exec.Command(executable, WorkerCommand)
	control, err := command.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	return command, control, nil
}

// RunWorker is an internal CLI entry, never an API or model tool. The parent
// keeps stdin open as a liveness lease. EOF after a crash kills and reaps the
// exact owned engine; no process lookup, shell or external daemon is involved.
func RunWorker(input io.Reader) int {
	var request workerRequest
	decoder := json.NewDecoder(io.LimitReader(input, 64<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || !filepath.IsAbs(request.Dir) || !strings.HasPrefix(filepath.Base(request.Dir), ".process-") || len(request.Args) > 64 || !filepath.IsAbs(request.SocketDir) || !strings.HasPrefix(filepath.Base(request.SocketDir), ".ffuuzz-model-") {
		return 1
	}
	defer func() { _ = os.RemoveAll(request.Dir); _ = os.RemoveAll(request.SocketDir) }()
	command := exec.Command(filepath.Join(filepath.Dir(request.Dir), RuntimeVersion, "llama-server"), request.Args...)
	command.Dir = request.Dir
	command.Env = cleanEnvironment(request.Dir)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if command.Start() != nil {
		return 1
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = command.Wait()
		close(done)
	}()
	parentGone := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, input); close(parentGone) }()
	select {
	case <-done:
		if waitErr != nil {
			return 1
		}
		return 0
	case <-parentGone:
		_ = command.Process.Kill()
		<-done
		return 0
	}
}

func cleanEnvironment(work string) []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=" + work, "TMPDIR=" + work, "LLAMA_CACHE=" + work, "HF_HUB_OFFLINE=1"}
}
