package modulectl

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const (
	startupTimeout  = 5 * time.Second
	shutdownTimeout = 5 * time.Second
	stopPollWait    = 3 * time.Second
)

type Diagnosis struct {
	State    *State
	OK       bool
	Issues   []string
	Warnings []string
}

func (m *Manager) saveState(st State) error {
	return writeState(m.StatePath, st)
}

func (m *Manager) healthWithRetry(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last error
	for {
		last = m.health()
		if last == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return last
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Start activates an initialized or stopped module. For modules with a
// Start command it runs the command in a new process group, records the PID,
// and requires a passing health observation before reporting running. A
// failed start is persisted as failed and the process is terminated.
func (m *Manager) Start() (*State, error) {
	return m.withState("start", false, func(st *State) error {
		if st.Revision == 0 {
			return fmt.Errorf("%w: run install/initialize first", ErrNotInstalled)
		}
		if st.Phase == "running" {
			return nil
		}
		if st.Phase != "initialized" && st.Phase != "stopped" {
			return fmt.Errorf("start requires initialized or stopped, got %s", st.Phase)
		}
		if err := m.dependenciesReady(); err != nil {
			return err
		}
		if err := st.Transition("starting", "start"); err != nil {
			return err
		}
		if err := m.saveState(*st); err != nil {
			return err
		}
		if len(m.Spec.Start) > 0 {
			cmd := exec.Command("sh", "-c", m.Spec.Start)
			cmd.Dir = m.ModuleDir
			// Keep supervised processes from inheriting the caller's
			// output pipe; lifecycle logs are recorded by the host/service
			// integration rather than by the controller.
			cmd.Stdout = nil
			cmd.Stderr = nil
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				st.Phase = "failed"
				st.LastError = err.Error()
				return fmt.Errorf("start process: %w", err)
			}
			st.PID = cmd.Process.Pid
			m.process = cmd
			if err := m.saveState(*st); err != nil {
				return err
			}
		} else {
			st.PID = 0
		}
		if err := m.healthWithRetry(startupTimeout); err != nil {
			if st.PID != 0 {
				terminateGroup(st.PID)
			}
			st.PID = 0
			st.Phase = "failed"
			st.LastError = err.Error()
			return fmt.Errorf("health after start: %w", err)
		}
		st.Phase = "running"
		st.LastError = ""
		return nil
	})
}

// Stop gracefully terminates a supervised process group and transitions
// through stopping to stopped. It never deletes state, backups or data.
func (m *Manager) Stop() (*State, error) {
	return m.withState("stop", false, func(st *State) error {
		if st.Revision == 0 {
			return fmt.Errorf("%w: run install first", ErrNotInstalled)
		}
		if st.Phase == "stopped" {
			return nil
		}
		if st.Phase != "running" && st.Phase != "degraded" && st.Phase != "starting" {
			return fmt.Errorf("stop requires running/degraded/starting, got %s", st.Phase)
		}
		if err := st.Transition("stopping", "stop"); err != nil {
			return err
		}
		if err := m.saveState(*st); err != nil {
			return err
		}
		if st.PID != 0 {
			terminateGroup(st.PID)
			if m.process != nil {
				_ = m.process.Wait()
				m.process = nil
			}
			deadline := time.Now().Add(shutdownTimeout)
			for time.Now().Before(deadline) {
				if err := syscall.Kill(-st.PID, 0); err != nil {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			st.PID = 0
		}
		st.Phase = "stopped"
		st.LastError = ""
		return nil
	})
}

// Restart stops and starts in one authorized lifecycle sequence.
func (m *Manager) Restart() (*State, error) {
	if _, err := m.Stop(); err != nil {
		return nil, err
	}
	return m.Start()
}

// Diagnose is read-only. It checks process liveness, health, required files
// and dependency readiness; it does not mutate phase or process state.
func (m *Manager) Diagnose() (*Diagnosis, error) {
	if _, err := os.Stat(m.Root); err != nil {
		if os.IsNotExist(err) {
			return &Diagnosis{OK: false, Issues: []string{"module is not installed"}}, nil
		}
		return nil, err
	}
	st, err := m.readState()
	if err != nil {
		return nil, err
	}
	d := &Diagnosis{State: &st}
	if st.Revision == 0 {
		d.Issues = append(d.Issues, "module is not installed")
		d.OK = false
		return d, nil
	}
	if st.Binary != "" {
		if info, err := os.Stat(st.Binary); err != nil || !info.Mode().IsRegular() {
			d.Issues = append(d.Issues, "recorded binary is missing or not regular: "+st.Binary)
		}
	}
	if st.StateDir != "" {
		if info, err := os.Stat(st.StateDir); err != nil || !info.IsDir() {
			d.Issues = append(d.Issues, "state directory missing or not a directory: "+st.StateDir)
		}
	}
	supervised := len(m.Spec.Start) > 0
	if st.PID != 0 {
		if err := syscall.Kill(st.PID, 0); err != nil {
			if supervised {
				d.Issues = append(d.Issues, fmt.Sprintf("supervised process %d is not running", st.PID))
			} else {
				d.Warnings = append(d.Warnings, fmt.Sprintf("recorded PID %d is not running (module may be activation-only)", st.PID))
			}
		}
	}
	healthErr := m.health()
	if healthErr != nil {
		switch st.Phase {
		case "running", "starting", "degraded", "recovering":
			d.Issues = append(d.Issues, "health check failed: "+healthErr.Error())
		case "failed":
			d.Issues = append(d.Issues, "module is failed: "+healthErr.Error())
		default:
			d.Warnings = append(d.Warnings, "health check not active: "+healthErr.Error())
		}
	}
	if st.Phase == "running" && supervised && st.PID == 0 {
		d.Issues = append(d.Issues, "running module has no supervised PID")
	}
	if err := m.dependenciesReady(); err != nil {
		d.Warnings = append(d.Warnings, "dependencies: "+err.Error())
	}
	d.OK = len(d.Issues) == 0
	return d, nil
}

func (m *Manager) dependenciesReady() error {
	ids, err := m.dependencyList()
	if err != nil {
		return err
	}
	for _, id := range ids {
		data, err := os.ReadFile(filepath.Join(m.Root, id, "state.json"))
		if err != nil {
			return fmt.Errorf("dependency %s is not installed: %w", id, err)
		}
		var st State
		if err := json.Unmarshal(data, &st); err != nil {
			return fmt.Errorf("dependency %s state: %w", id, err)
		}
		switch st.Phase {
		case "initialized", "running", "degraded":
			continue
		default:
			return fmt.Errorf("dependency %s is %s, need initialized/running/degraded", id, st.Phase)
		}
	}
	return nil
}

func terminateGroup(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(stopPollWait)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pid, 0); err != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
