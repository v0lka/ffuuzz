//go:build darwin

package localdb

import (
	"context"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestAdoptedAlreadyGoneRequiresCleanControlIdentity(t *testing.T) {
	for _, scenario := range []string{"clean", "crashed", "wrong identity"} {
		t.Run(scenario, func(t *testing.T) {
			m := helperManager(t, false)
			launch := preserveLaunchFixture(t, m)
			pid := m.process.command.Process.Pid
			if err := m.process.command.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			<-m.process.done
			m.process = nil // This manager has adopted a process, not a Wait handle.
			m.launch.PID = pid
			m.adopted = m.launch
			switch scenario {
			case "crashed":
				controlDataFixture(t, m, m.cluster.SystemIdentifier, "in production")
			case "wrong identity":
				controlDataFixture(t, m, "987654321", "shut down")
			}
			err := m.Close(context.Background())
			if scenario == "clean" {
				if err != nil || !m.closed || m.adopted != nil || m.lock != nil {
					t.Fatalf("clean, already gone postmaster not acknowledged: %v", err)
				}
				if _, err := os.Stat(launch); !os.IsNotExist(err) {
					t.Fatal("clean launch record survived")
				}
			} else {
				if err == nil || m.closed || m.adopted == nil {
					t.Fatal("unknown previous shutdown acknowledged")
				}
				assertLeaseHeld(t, m)
				if _, err := os.Stat(launch); err != nil {
					t.Fatal("recovery record was removed")
				}
			}
		})
	}
}

// A reaped orphan may briefly remain a Darwin zombie with cleared credentials.
// It is no longer signalable; the control file still decides clean shutdown.
func TestDarwinZombieIsNotAlive(t *testing.T) {
	info := &unix.KinfoProc{}
	info.Proc.P_pid = 123
	info.Proc.P_stat = 5
	_, alive, err := birthFromInfo(info, 123)
	if err != nil || alive {
		t.Fatal("zombie was treated as a live foreign process")
	}
	info.Proc.P_stat = 2
	info.Eproc.Ucred.Uid = uint32(os.Geteuid())
	info.Proc.P_starttime.Sec = 42
	_, alive, err = birthFromInfo(info, 123)
	if err != nil || !alive {
		t.Fatal("live process was treated as exited")
	}
}
