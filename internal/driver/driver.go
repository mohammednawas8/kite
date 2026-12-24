// Package driver is the boundary between Kite and a device automation tool (agent-device, Maestro, ...).
// Swapping tools means writing a new Driver and changing one config line. No tool's own types appear here.
package driver

import (
	"fmt"
	"strings"
)

type Platform string

const (
	Android Platform = "android"
	IOS     Platform = "ios"
)

func ParsePlatform(value string) (Platform, error) {
	switch p := Platform(strings.ToLower(value)); p {
	case Android, IOS:
		return p, nil
	}
	return "", fmt.Errorf("unknown platform '%s' (use android or ios)", value)
}

type Driver interface {
	// Start connects to the device and returns a session for one test.
	Start(device Device, app AppBuild) (Session, error)
	RecordsVideo() bool
	// ClaimedDevices are ids the tool still holds for a session (e.g. emulator-5554). A device that died mid-test can
	// stay held long after, so a newly started emulator must not take one of these ids.
	ClaimedDevices() []string
}

// Session is a connection to one device for one test. Always close it, even when the test fails.
// Errors are infrastructure problems; what went wrong inside the app comes back as a Result.
type Session interface {
	// InstallApp installs or reinstalls the build, which also resets the app's data.
	InstallApp(build AppBuild) error
	LaunchApp() error
	// ReadScreen reads the current screen. Refs in the result are valid until the next action.
	ReadScreen() (*Screen, error)
	// Perform does one action and waits for the UI to settle.
	Perform(action Action) (Result, error)
	// StartRecording returns nil when the tool can't record.
	StartRecording(output string) Recording
	// StartLogs captures the device's logs (logcat on Android, the system log on iOS) when the tool can.
	StartLogs()
	// MarkLogs adds a marker line to the device logs, so a step can be found in them.
	MarkLogs(message string)
	// StopLogs returns the log file, or "" when nothing was captured.
	StopLogs() string
	Close()
}

type Recording interface {
	// Stop returns the video files (long Android recordings can be split into chunks).
	Stop() []string
}

type Device struct {
	Platform Platform
	// Name is the emulator or simulator name, or "" for the tool's default.
	Name string
	// Serial is a running device's id (e.g. emulator-5556). When set it selects the device instead of Name.
	Serial string
}

type AppBuild struct {
	// AppID is the Android package name or iOS bundle id.
	AppID string
	// Path is the APK or simulator .app, or "" when the app is already installed.
	Path string
}

type Status string

const (
	Done Status = "done"
	// NotFound: the ref no longer exists because the screen changed. The executor reads the screen again and retries.
	NotFound Status = "element not found"
	// Failed: the action was refused or had no effect. The verdict judges it.
	Failed Status = "failed"
)

type Result struct {
	Status Status
	Reason string
}

func (r Result) String() string {
	if r.Status == Failed {
		return "failed: " + r.Reason
	}
	return string(r.Status)
}

// Error is an infrastructure problem (device gone, tool crashed). Reported as an infra error, never as a failed test.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func Errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }
