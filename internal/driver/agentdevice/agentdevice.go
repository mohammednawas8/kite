// Package agentdevice drives devices with Callstack's agent-device CLI (https://github.com/callstack/agent-device).
// Every call runs `agent-device <command> --session <name> --json` and reads the {"success": ..., "data": ...} reply.
// Requires Node.js 22.12+ and `npm i -g agent-device`.
package agentdevice

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/jsonv"
)

const commandTimeout = 120 * time.Second

type output struct {
	exitCode       int
	stdout, stderr string
}

// runFunc runs a command line. A field, so the driver can be tested without a device.
type runFunc func(command []string) (output, error)

type Driver struct {
	binary string
	run    runFunc
}

func New(binary string) *Driver { return &Driver{binary, runProcess} }

func (d *Driver) RecordsVideo() bool { return true }

// ClaimedDevices is best effort: no answer means nothing to avoid. Claims whose owner died are only listed with --stale.
func (d *Driver) ClaimedDevices() []string {
	var ids []string
	for _, extra := range [][]string{nil, {"--stale"}} {
		out, err := d.run(slices.Concat([]string{d.binary, "device", "status"}, extra, []string{"--json"}))
		if err != nil {
			continue
		}
		reply, err := jsonv.Parse(out.stdout)
		if err != nil {
			continue
		}
		for _, claim := range reply.Get("data", "claims").Items() {
			if id, ok := claim.Get("device", "id").Str(); ok && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (d *Driver) Start(device driver.Device, app driver.AppBuild) (driver.Session, error) {
	return &session{d: d, device: device, app: app, name: "kite-" + strings.ToLower(rand.Text()[:8])}, nil
}

type session struct {
	d       *Driver
	device  driver.Device
	app     driver.AppBuild
	name    string
	opened  bool
	logFile string
}

func (s *session) InstallApp(build driver.AppBuild) error {
	if build.Path == "" {
		return nil
	}
	if !exists(build.Path) {
		return driver.Errorf("App build not found: %s", build.Path)
	}
	// `reinstall` uninstalls first; plain `install` keeps the app's saved data, so tests would leak state into each other.
	_, err := s.must(true, "reinstall", build.AppID, build.Path)
	return err
}

func (s *session) LaunchApp() error {
	if _, err := s.command(true, "settings", "animations", "off"); err != nil {
		return err
	}
	if _, err := s.must(true, "open", s.app.AppID, "--relaunch", "--no-snapshot"); err != nil {
		return err
	}
	s.opened = true
	return nil
}

func (s *session) ReadScreen() (*driver.Screen, error) {
	// The full tree, not `-i` (interactive only): plain text is what tells the models whether a step worked.
	data, err := s.must(false, "snapshot")
	if err != nil {
		return nil, err
	}
	nodes := data.Get("nodes")
	if !nodes.IsArray() {
		return nil, driver.Errorf("agent-device snapshot returned no nodes")
	}
	screen := &driver.Screen{}
	for _, node := range nodes.Items() {
		if e, ok := toElement(node); ok {
			screen.Elements = append(screen.Elements, e)
		}
		screen.HiddenContentAbove = screen.HiddenContentAbove || node.Get("hiddenContentAbove").Bool(false)
		screen.HiddenContentBelow = screen.HiddenContentBelow || node.Get("hiddenContentBelow").Bool(false)
	}
	screen.Screenshot, err = s.screenshot()
	return screen, err
}

func (s *session) screenshot() ([]byte, error) {
	dir, err := os.MkdirTemp("", "kite-shot-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "screen.png")
	if r, err := s.command(false, "screenshot", file); err != nil || !r.success {
		return nil, err
	}
	png, err := os.ReadFile(file)
	if err != nil || len(png) == 0 {
		return nil, nil // A missing picture is not worth failing a test over: the element list is still there.
	}
	return png, nil
}

func (s *session) Perform(a driver.Action) (driver.Result, error) {
	var args []string
	switch a.Kind {
	case driver.Tap:
		args = []string{"press", strings.Join(append([]string{a.Target}, a.More...), ","), "--settle"}
	case driver.TypeText:
		args = []string{"fill", a.Target, a.Text, "--settle"}
	case driver.Scroll:
		args = []string{"scroll", a.Direction, "--settle"}
	case driver.PressBack:
		args = []string{"back", "--settle"}
	case driver.PressEnter:
		args = []string{"keyboard", "enter"}
	case driver.OpenLink:
		args = []string{"open", a.URL}
	case driver.HideKeyboard:
		args = []string{"keyboard", "dismiss"}
	case driver.Wait:
		time.Sleep(a.For)
		return driver.Result{Status: driver.Done}, nil
	default:
		return driver.Result{}, fmt.Errorf("agent-device: unknown action '%s'", a.Kind)
	}
	r, err := s.command(false, args...)
	switch {
	case err != nil:
		return driver.Result{}, err
	case r.success:
		return driver.Result{Status: driver.Done}, nil
	case r.isInfraError():
		return driver.Result{}, driver.Errorf("agent-device %s failed: %s", args[0], r.message)
	case a.Target != "" && r.isMissingTarget():
		return driver.Result{Status: driver.NotFound}, nil
	}
	return driver.Result{Status: driver.Failed, Reason: r.message}, nil
}

type recording struct {
	s    *session
	path string
}

func (s *session) StartRecording(path string) driver.Recording {
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return nil
	}
	// Recording is evidence, not a reason to fail the test.
	if r, err := s.command(false, "record", "start", path); err != nil || !r.success {
		return nil
	}
	return &recording{s, path}
}

func (r *recording) Stop() []string {
	stopped, err := r.s.command(false, "record", "stop", r.path)
	if err != nil {
		return nil
	}
	var files []string
	add := func(path string) {
		if path != "" && !slices.Contains(files, path) && exists(path) {
			files = append(files, path)
		}
	}
	for _, artifact := range stopped.data.Get("artifacts").Items() {
		add(artifact.Get("path").Text(""))
	}
	add(r.path)
	return files
}

func (s *session) StartLogs() {
	if r, err := s.command(false, "logs", "start"); err == nil {
		s.logFile = r.data.Get("path").Text("")
	}
}

func (s *session) MarkLogs(message string) {
	if s.logFile != "" {
		s.command(false, "logs", "mark", message)
	}
}

func (s *session) StopLogs() string {
	file := s.logFile
	if file == "" {
		return ""
	}
	s.logFile = ""
	s.command(false, "logs", "stop")
	if !exists(file) {
		return ""
	}
	return file
}

func (s *session) Close() {
	if s.opened {
		s.command(false, "close")
	}
	s.opened = false
}

type reply struct {
	success               bool
	data                  jsonv.V
	code, reason, message string
}

func (r reply) mentions(words ...string) bool {
	all := strings.ToLower(r.code + " " + r.reason + " " + r.message)
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(all, w) })
}

// isInfraError: the device or tool is broken, so this is an infra error rather than a failed test.
func (r reply) isInfraError() bool {
	return r.mentions("device_not_found", "device_in_use", "session_not_found", "daemon", "unauthorized")
}

// isMissingTarget: the target ref went stale or doesn't exist on the current screen.
func (r reply) isMissingTarget() bool {
	return r.mentions("stale", "not_found", "not found", "no element", "ref")
}

// must is command for calls that have to work: an unsuccessful reply is an error too.
func (s *session) must(selectDevice bool, args ...string) (jsonv.V, error) {
	r, err := s.command(selectDevice, args...)
	if err == nil && !r.success {
		err = driver.Errorf("agent-device %s failed: %s", args[0], r.message)
	}
	return r.data, err
}

func (s *session) command(selectDevice bool, args ...string) (reply, error) {
	command := slices.Concat([]string{s.d.binary}, args, []string{"--session", s.name})
	if selectDevice {
		command = append(command, "--platform", string(s.device.Platform))
		if s.device.Serial != "" {
			command = append(command, "--serial", s.device.Serial)
		} else if s.device.Name != "" {
			command = append(command, "--device", s.device.Name)
		}
	}
	out, err := s.d.run(append(command, "--json"))
	if err != nil {
		return reply{}, driver.Errorf("Could not run '%s'. Is agent-device installed (npm i -g agent-device)? %v", s.d.binary, err)
	}
	json, err := jsonv.Parse(out.stdout)
	if err != nil || json.Object() == nil {
		text := out.stderr
		if strings.TrimSpace(text) == "" {
			text = out.stdout
		}
		return reply{}, driver.Errorf("agent-device %s produced no JSON (exit %d): %s", args[0], out.exitCode, text[:min(len(text), 500)])
	}
	message := out.stderr
	if strings.TrimSpace(message) == "" {
		message = "unknown error"
	}
	return reply{
		success: json.Get("success").Bool(false),
		data:    json.Get("data"),
		code:    json.Get("error", "code").Text(""),
		reason:  json.Get("error", "details", "reason").Text(""),
		message: json.Get("error", "message").Text(message),
	}, nil
}

func toElement(node jsonv.V) (driver.Element, bool) {
	none := driver.Element{}
	ref := node.Get("ref").Text("")
	text, ok := node.Get("label").Str()
	if !ok {
		text = node.Get("text").Text("")
	}
	if !ok && text == "" {
		text = node.Get("value").Text("")
	}
	blank := strings.TrimSpace(text) == ""
	// Nodes with no ref can't be acted on, but their text still tells the model what's on screen.
	if ref == "" && blank {
		return none, false
	}
	// The status/navigation bar and empty layout containers are noise in a prompt.
	if !node.Get("systemBar").IsNull() {
		return none, false
	}
	id, editable := node.Get("identifier").Text(""), node.Get("editable").Bool(false)
	if blank && id == "" && !editable && !node.Get("hittable").Bool(false) {
		return none, false
	}
	switch {
	case ref == "":
		ref = "~" + node.Get("index").Text("0")
	case !strings.HasPrefix(ref, "@"):
		ref = "@" + ref
	}
	e := driver.Element{Ref: ref, Role: roleOf(node, editable), Text: text, TestID: id, Editable: editable, Disabled: !node.Get("enabled").Bool(true)}
	if rect := node.Get("rect"); rect.Object() != nil {
		e.Hidden = rect.Get("width").Float(0) <= 0 || rect.Get("height").Float(0) <= 0
	}
	switch {
	case node.Get("checked").IsBool() && node.Get("checked").Bool(false):
		e.State = "checked"
	case node.Get("checked").IsBool():
		e.State = "unchecked"
	case node.Get("selected").Bool(false):
		e.State = "selected"
	}
	return e, true
}

func roleOf(node jsonv.V, editable bool) driver.Role {
	if editable {
		return driver.TextField
	}
	hint := strings.ToLower(node.Get("kind").Text("") + " " + node.Get("role").Text("") + " " + node.Get("type").Text(""))
	// The first match wins, so the order matters: "textfield" before "text".
	for _, r := range []struct {
		role  driver.Role
		words []string
	}{
		{driver.Button, []string{"button"}},
		{driver.TextField, []string{"textfield", "text-field", "edittext", "input", "search"}},
		{driver.Switch, []string{"switch", "toggle"}},
		{driver.Checkbox, []string{"checkbox"}},
		{driver.Link, []string{"link"}},
		{driver.Tab, []string{"tab"}},
		{driver.Image, []string{"image", "icon"}},
		{driver.List, []string{"list", "cell", "collection", "recycler"}},
		{driver.Text, []string{"text", "label"}},
	} {
		if slices.ContainsFunc(r.words, func(w string) bool { return strings.Contains(hint, w) }) {
			return r.role
		}
	}
	return driver.Other
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func runProcess(command []string) (output, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// A daemon the command left behind may hold the pipes open; don't wait for it.
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return output{124, stdout.String(), fmt.Sprintf("Timed out after %s: %s", commandTimeout, strings.Join(command, " "))}, nil
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) {
		return output{}, err
	}
	return output{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}, nil
}
