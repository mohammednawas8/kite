package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
)

// Emulators starts read-only copies of one Android emulator and stops them again, for parallel runs. -read-only is what
// lets several copies of one AVD run together; each copy drops its changes on exit. Only ever stops what it started.
type Emulators struct {
	AVD      string
	Headless bool
	// Avoid lists emulator ids that must not be used, asked before every launch (see Driver.ClaimedDevices).
	Avoid func() []string

	launching sync.Mutex // One launch at a time, so two workers replacing devices cannot pick the same port.
	mu        sync.Mutex
	copies    []*emulator
	closed    bool
	usedPorts []int
}

type emulator struct {
	serial, log string
	cmd         *exec.Cmd
	exited      chan struct{}
}

const bootTimeout = 180 * time.Second

func (e *emulator) running() bool {
	select {
	case <-e.exited:
		return false
	default:
		return true
	}
}

func (e *emulator) booted() bool {
	return strings.TrimSpace(output(30*time.Second, "adb", "-s", e.serial, "shell", "getprop", "sys.boot_completed")) == "1"
}

// Start boots count copies at the same time and returns their ids, e.g. [emulator-5556 emulator-5558].
func (m *Emulators) Start(count int) ([]string, error) {
	// Ctrl-C must not leave emulators behind.
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-interrupted
		m.Close()
		os.Exit(130)
	}()
	serials, err := m.launch(count)
	if err != nil {
		m.Close()
	}
	return serials, err
}

// Replace swaps a copy that crashed or froze for a fresh one and returns the new id. Returns "" when serial still
// answers (the problem is not the emulator) or when no replacement could be booted.
func (m *Emulators) Replace(serial string) string {
	m.mu.Lock()
	i := slices.IndexFunc(m.copies, func(e *emulator) bool { return e.serial == serial })
	if i < 0 {
		m.mu.Unlock()
		return ""
	}
	old := m.copies[i]
	m.mu.Unlock()
	if old.running() && old.booted() {
		return ""
	}
	old.cmd.Process.Kill()
	m.forget(old)
	if fresh, err := m.launch(1); err == nil {
		return fresh[0]
	}
	return ""
}

func (m *Emulators) forget(gone ...*emulator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.copies = slices.DeleteFunc(m.copies, func(e *emulator) bool { return slices.Contains(gone, e) })
}

func (m *Emulators) launch(count int) ([]string, error) {
	m.launching.Lock()
	defer m.launching.Unlock()
	binary, err := emulatorBinary()
	if err != nil {
		return nil, err
	}
	used := output(30*time.Second, "adb", "devices") + "\n" + strings.Join(m.Avoid(), "\n")
	for _, port := range m.usedPorts { // Skipped too: a crashed copy's id is not reused.
		used += fmt.Sprintf("\nemulator-%d", port)
	}
	ports, err := freePorts(used, count)
	if err != nil {
		return nil, err
	}
	m.usedPorts = append(m.usedPorts, ports...)

	var launched []*emulator
	stop := func(err error) ([]string, error) {
		for _, e := range launched {
			e.cmd.Process.Kill()
		}
		m.forget(launched...)
		return nil, err
	}
	for _, port := range ports {
		e, err := m.startOne(binary, port)
		if err != nil {
			return stop(err)
		}
		launched = append(launched, e)
	}
	deadline := time.Now().Add(bootTimeout)
	var serials []string
	for _, e := range launched {
		if err := m.waitForBoot(e, deadline); err != nil {
			return stop(err)
		}
		serials = append(serials, e.serial)
	}
	return serials, nil
}

func (m *Emulators) startOne(binary string, port int) (*emulator, error) {
	e := &emulator{serial: fmt.Sprintf("emulator-%d", port), log: filepath.Join(os.TempDir(), fmt.Sprintf("kite-emulator-%d.log", port)), exited: make(chan struct{})}
	log, err := os.Create(e.log)
	if err != nil {
		return nil, driver.Errorf("Could not start emulators: %v", err)
	}
	defer log.Close()
	command := emulatorCommand(binary, m.AVD, port, m.Headless)
	e.cmd = exec.Command(command[0], command[1:]...)
	e.cmd.Stdout, e.cmd.Stderr = log, log
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed { // Closed while starting (Ctrl-C): nobody else would stop this one.
		return nil, driver.Errorf("Stopped while starting emulators")
	}
	if err := e.cmd.Start(); err != nil {
		return nil, driver.Errorf("Could not start emulators: %v", err)
	}
	go func() { e.cmd.Wait(); close(e.exited) }()
	m.copies = append(m.copies, e)
	return e, nil
}

func (m *Emulators) waitForBoot(e *emulator, deadline time.Time) error {
	for time.Now().Before(deadline) && e.running() {
		if e.booted() {
			return nil
		}
		time.Sleep(2 * time.Second)
	}
	text, _ := os.ReadFile(e.log)
	lines := strings.Split(strings.TrimSpace(string(text)), "\n")
	tail := strings.Join(lines[max(0, len(lines)-20):], "\n")
	switch {
	case strings.Contains(tail, "Another emulator instance is running"):
		return driver.Errorf("Emulator '%s' is already open. Close it and run again: parallel runs start their own copies.", m.AVD)
	case !e.running():
		return driver.Errorf("Emulator copy %s of '%s' stopped while booting. Its log (%s):\n%s", e.serial, m.AVD, e.log, tail)
	}
	return driver.Errorf("Emulator copy %s of '%s' did not boot within %.0f s. Its log (%s):\n%s", e.serial, m.AVD, bootTimeout.Seconds(), e.log, tail)
}

// Close stops every copy. Safe to call twice; a second call waits for the first.
func (m *Emulators) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, e := range m.copies {
		if e.running() {
			output(30*time.Second, "adb", "-s", e.serial, "emu", "kill")
		}
	}
	for _, e := range m.copies {
		select {
		case <-e.exited:
		case <-time.After(10 * time.Second):
			e.cmd.Process.Kill()
		}
	}
	m.copies = nil
}

func emulatorBinary() (string, error) {
	if path, err := exec.LookPath("emulator"); err == nil {
		return path, nil
	}
	home, _ := os.UserHomeDir()
	for _, sdk := range []string{os.Getenv("ANDROID_HOME"), os.Getenv("ANDROID_SDK_ROOT"), filepath.Join(home, "Library/Android/sdk")} {
		if path, err := exec.LookPath(filepath.Join(sdk, "emulator", "emulator")); sdk != "" && err == nil {
			return path, nil
		}
	}
	return "", driver.Errorf("Android 'emulator' tool not found on PATH or under ANDROID_HOME, ANDROID_SDK_ROOT, ~/Library/Android/sdk")
}

// output runs a command and returns what it printed. A command that hangs is stopped at the timeout.
func output(timeout time.Duration, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second // adb may leave its server holding the output open.
	out, _ := cmd.CombinedOutput()
	return string(out)
}

var emulatorID = regexp.MustCompile(`emulator-(\d+)`)

// freePorts picks emulator console ports (even, 5554 to 5682), skipping the emulators named in used.
func freePorts(used string, count int) ([]int, error) {
	taken := map[int]bool{}
	for _, m := range emulatorID.FindAllStringSubmatch(used, -1) {
		port, _ := strconv.Atoi(m[1])
		taken[port] = true
	}
	var free []int
	for port := 5554; port <= 5682 && len(free) < count; port += 2 {
		if !taken[port] {
			free = append(free, port)
		}
	}
	if len(free) < count {
		return nil, driver.Errorf("Only %d free emulator ports, %d needed", len(free), count)
	}
	return free, nil
}

func emulatorCommand(binary, avd string, port int, headless bool) []string {
	command := []string{binary, "-avd", avd, "-read-only", "-port", strconv.Itoa(port), "-no-snapshot-save", "-no-boot-anim"}
	if headless { // CI machines have no GPU or sound card.
		command = append(command, "-no-window", "-gpu", "swiftshader_indirect", "-noaudio", "-camera-back", "none")
	}
	return command
}
