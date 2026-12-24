package agentdevice

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mohammednawas8/kite/internal/driver"
)

// scripted answers agent-device commands with canned JSON and remembers what was called.
func scripted(replies map[string]string) (*Driver, *[][]string) {
	var calls [][]string
	return &Driver{"agent-device", func(command []string) (output, error) {
		calls = append(calls, command)
		reply, ok := replies[command[1]]
		if !ok {
			reply = `{"success": true, "data": {}}`
		}
		return output{0, reply, ""}, nil
	}}, &calls
}

func open(d *Driver, device driver.Device) driver.Session {
	s, _ := d.Start(device, driver.AppBuild{AppID: "com.example.app"})
	return s
}

var pixel = driver.Device{Platform: driver.Android, Name: "Pixel_8"}

func isInfra(err error) bool { var e *driver.Error; return errors.As(err, &e) }

func TestSnapshotBecomesElements(t *testing.T) {
	d, calls := scripted(map[string]string{"snapshot": `{"success": true, "data": {"nodes": [
		{"index": 1, "ref": "e1", "kind": "button", "label": "Continue", "identifier": "continue_button", "rect": {"x":0,"y":0,"width":100,"height":40}},
		{"index": 2, "ref": "e2", "type": "android.widget.EditText", "editable": true, "value": "+9715", "identifier": "phone_input", "rect": {"x":0,"y":50,"width":100,"height":40}},
		{"index": 3, "label": "Welcome"},
		{"index": 4, "ref": "e4", "kind": "text", "label": "7:09", "systemBar": "status"},
		{"index": 5, "ref": "e5", "kind": "group"},
		{"index": 6, "ref": "e6", "kind": "group", "hittable": true, "checked": false, "enabled": false},
		{"index": 7, "ref": "e7", "kind": "text", "label": "gone", "rect": {"x":0,"y":0,"width":0,"height":0}}
	]}}`})
	screen, err := open(d, pixel).ReadScreen()
	if err != nil {
		t.Fatal(err)
	}
	want := []driver.Element{
		{Ref: "@e1", Role: driver.Button, Text: "Continue", TestID: "continue_button"},
		{Ref: "@e2", Role: driver.TextField, Text: "+9715", TestID: "phone_input", Editable: true},
		{Ref: "~3", Role: driver.Other, Text: "Welcome"},
		{Ref: "@e6", Role: driver.Other, State: "unchecked", Disabled: true},
		{Ref: "@e7", Role: driver.Text, Text: "gone", Hidden: true},
	}
	if !slices.Equal(screen.Elements, want) {
		t.Errorf("system bars and empty containers are dropped, unlabeled tappable ones stay\ngot  %+v\nwant %+v", screen.Elements, want)
	}
	if call := (*calls)[0]; !slices.Contains(call, "--json") || !slices.Contains(call, "--session") || slices.Contains(call, "-i") {
		t.Errorf("-i would hide plain text: %v", call)
	}
}

func TestHiddenContentTellsTheModelsToScroll(t *testing.T) {
	d, _ := scripted(map[string]string{"snapshot": `{"success": true, "data": {"nodes": [
		{"index": 1, "ref": "e1", "type": "ComposeView", "scrollable": true, "hiddenContentBelow": true},
		{"index": 2, "ref": "e2", "kind": "text", "label": "Bubble Sort"}]}}`})
	screen, _ := open(d, pixel).ReadScreen()
	if got := screen.Render(driver.PromptElements); !strings.HasSuffix(got, "(More content below: scroll to reveal it.)") {
		t.Error(got)
	}
	screen.HiddenContentBelow = false
	if got := screen.Render(driver.PromptElements); strings.Contains(got, "More content") {
		t.Error("no hint when nothing is hidden: " + got)
	}
}

func TestActionsMapToCommands(t *testing.T) {
	d, calls := scripted(nil)
	s := open(d, pixel)
	for want, a := range map[string]driver.Action{
		"press @e3 --settle":         {Kind: driver.Tap, Target: "@e3"},
		"press @e3,@e4,@e3 --settle": {Kind: driver.Tap, Target: "@e3", More: []string{"@e4", "@e3"}},
		"fill @e7 200 --settle":      {Kind: driver.TypeText, Target: "@e7", Text: "200"},
		"scroll down --settle":       {Kind: driver.Scroll, Direction: "down"},
		"back --settle":              {Kind: driver.PressBack},
		"keyboard enter":             {Kind: driver.PressEnter},
		"keyboard dismiss":           {Kind: driver.HideKeyboard},
	} {
		if r, err := s.Perform(a); err != nil || r.Status != driver.Done {
			t.Errorf("%s: %v, %v", want, r, err)
		}
		if got := strings.Join((*calls)[len(*calls)-1], " "); !strings.HasPrefix(got, "agent-device "+want+" --session kite-") {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestProblemsAreSortedIntoTestAndInfrastructure(t *testing.T) {
	tap := driver.Action{Kind: driver.Tap, Target: "@e3"}
	perform := func(reply string) (driver.Result, error) {
		d, _ := scripted(map[string]string{"press": reply})
		return open(d, pixel).Perform(tap)
	}
	if r, err := perform(`{"success": false, "error": {"code": "COMMAND_FAILED", "message": "ref is stale", "details": {"reason": "stale_ref"}}}`); err != nil || r.Status != driver.NotFound {
		t.Errorf("a stale ref is a test-level result: %v, %v", r, err)
	}
	if r, err := perform(`{"success": false, "error": {"message": "covered by a dialog"}}`); err != nil || r != (driver.Result{Status: driver.Failed, Reason: "covered by a dialog"}) {
		t.Errorf("%v, %v", r, err)
	}
	if _, err := perform(`{"success": false, "error": {"code": "DEVICE_NOT_FOUND", "message": "emulator went away"}}`); !isInfra(err) {
		t.Errorf("a lost device is an infra error: %v", err)
	}
	if _, err := perform("command not found"); !isInfra(err) {
		t.Errorf("output that isn't JSON is an infra error: %v", err)
	}
	if _, err := open(New("/no/such/agent-device"), pixel).ReadScreen(); !isInfra(err) {
		t.Errorf("a missing tool is an infra error: %v", err)
	}
}

func TestSerialReplacesTheDeviceName(t *testing.T) {
	d, calls := scripted(nil)
	if err := open(d, driver.Device{Platform: driver.Android, Name: "Pixel_8", Serial: "emulator-5556"}).LaunchApp(); err != nil {
		t.Fatal(err)
	}
	launch := strings.Join((*calls)[1], " ")
	if !strings.Contains(launch, "open com.example.app --relaunch") || !strings.Contains(launch, "--platform android --serial emulator-5556") || strings.Contains(launch, "--device") {
		t.Error(launch)
	}
}

func TestClaimedDevices(t *testing.T) {
	// agent-device hides claims whose owner died unless asked with --stale; those are the ones a crash leaves behind.
	d := &Driver{"agent-device", func(command []string) (output, error) {
		id := "emulator-5560"
		if slices.Contains(command, "--stale") {
			id = "emulator-5554"
		}
		return output{0, `{"success": true, "data": {"claims": [{"device": {"id": "` + id + `"}}]}}`, ""}, nil
	}}
	if got := d.ClaimedDevices(); !slices.Equal(got, []string{"emulator-5560", "emulator-5554"}) {
		t.Error(got)
	}
	if got := New("/no/such/agent-device").ClaimedDevices(); len(got) != 0 {
		t.Errorf("no claims when agent-device cannot be asked: %v", got)
	}
}
