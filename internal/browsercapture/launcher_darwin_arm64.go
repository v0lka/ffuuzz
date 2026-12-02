package browsercapture

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"ffuuzz/internal/browserinstall"
	"golang.org/x/sys/unix"
)

func newPlatformChromeLauncher() Launcher {
	return &chromeLauncher{discover: browserinstall.Chrome, start: startOwnedChrome}
}

func profileOwnedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

type chromeProcess struct {
	command  *exec.Cmd
	done     chan struct{}
	waitErr  error // Published by closing done; read only after that close.
	stopOnce sync.Once
	stopped  chan struct{}
}

func startOwnedChrome(executable string, args, env []string, profile string) (Process, error) {
	command := exec.Command(executable, args...)
	command.Env, command.Dir = env, profile
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// No inherited stdin, stdout, stderr or application pipes enter the browser.
	if err := command.Start(); err != nil {
		return nil, err
	}
	p := &chromeProcess{command: command, done: make(chan struct{}), stopped: make(chan struct{})}
	go func() { p.waitErr = command.Wait(); close(p.done) }()
	return p, nil
}

func (p *chromeProcess) Done() <-chan struct{} { return p.done }

func (p *chromeProcess) Err() error {
	select {
	case <-p.done:
		return p.waitErr
	default:
		return nil
	}
}

func (p *chromeProcess) Exited() bool {
	select {
	case <-p.done:
		// Observation only: never signal a PID/group discovered by inspection.
		// A surviving helper or an uncertain/reused group retains the profile.
		return errors.Is(unix.Kill(-p.command.Process.Pid, 0), unix.ESRCH)
	default:
		return false
	}
}

func (p *chromeProcess) Stop(ctx context.Context) error {
	p.stopOnce.Do(func() {
		go func() {
			defer close(p.stopped)
			_ = p.command.Process.Signal(syscall.SIGTERM)
			grace := time.NewTimer(2 * time.Second)
			defer grace.Stop()
			deadline := time.NewTimer(4 * time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			// Wait can finish before Chrome's helpers; observe the private group without signalling it.
			for !p.Exited() {
				select {
				case <-grace.C:
					_ = p.command.Process.Kill()
				case <-deadline.C:
					return
				case <-ticker.C:
				}
			}
		}()
	})
	select {
	case <-p.stopped:
		if p.Exited() {
			return nil
		}
		return &Error{Code: "CHROME_LAUNCH_FAILED"}
	case <-ctx.Done():
		return ctx.Err()
	}
}
