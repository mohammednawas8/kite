// Package fake is an in-memory app made of screens and transitions. Tests and `kite run --driver fake` use it to try
// the whole pipeline without an emulator.
package fake

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/mohammednawas8/kite/internal/driver"
)

type App struct {
	Start   string
	Screens map[string][]Element
}

type Element struct {
	TestID string
	Role   driver.Role
	// Text is static, or a template using {field-id} to show what was typed into another field.
	Text string
	// GoesTo is the screen shown when the element is tapped.
	GoesTo string
}

type Driver struct{ App App }

func New() *Driver { return &Driver{Cashout} }

func (d *Driver) RecordsVideo() bool       { return false }
func (d *Driver) ClaimedDevices() []string { return nil }
func (d *Driver) Start(driver.Device, driver.AppBuild) (driver.Session, error) {
	return &session{app: d.App, current: d.App.Start, fields: map[string]string{}}, nil
}

type session struct {
	app     App
	current string
	history []string
	fields  map[string]string
}

func (s *session) InstallApp(driver.AppBuild) error { clear(s.fields); return nil }
func (s *session) LaunchApp() error                 { s.current, s.history = s.app.Start, nil; return nil }

func (s *session) ReadScreen() (*driver.Screen, error) {
	elements, ok := s.app.Screens[s.current]
	if !ok {
		return nil, fmt.Errorf("fake app has no screen '%s'", s.current)
	}
	screen := &driver.Screen{}
	for i, e := range elements {
		text := s.render(e.Text)
		if typed, ok := s.fields[e.TestID]; ok && e.Role == driver.TextField {
			text = typed
		}
		screen.Elements = append(screen.Elements, driver.Element{
			Ref: fmt.Sprintf("@e%d", i+1), Role: e.Role, Text: text, TestID: e.TestID, Editable: e.Role == driver.TextField,
		})
	}
	return screen, nil
}

func (s *session) Perform(a driver.Action) (driver.Result, error) {
	done := driver.Result{Status: driver.Done}
	if a.Kind == driver.PressBack && len(s.history) > 0 {
		s.current, s.history = s.history[len(s.history)-1], s.history[:len(s.history)-1]
	}
	if a.Kind != driver.Tap && a.Kind != driver.TypeText {
		return done, nil
	}
	elements := s.app.Screens[s.current]
	i, err := strconv.Atoi(strings.TrimPrefix(a.Target, "@e"))
	if err != nil || i < 1 || i > len(elements) {
		return driver.Result{Status: driver.NotFound}, nil
	}
	target := elements[i-1]
	if a.Kind == driver.TypeText {
		if target.Role != driver.TextField {
			return driver.Result{Status: driver.Failed, Reason: target.TestID + " is not a text field"}, nil
		}
		s.fields[target.TestID] = a.Text
	} else if target.GoesTo != "" {
		s.history = append(s.history, s.current)
		s.current = target.GoesTo
	}
	return done, nil
}

func (s *session) StartRecording(string) driver.Recording { return nil }
func (s *session) StartLogs()                             {}
func (s *session) MarkLogs(string)                        {}
func (s *session) StopLogs() string                       { return "" }
func (s *session) Close()                                 {}

var placeholder = regexp.MustCompile(`\{([a-z0-9_-]+)}`)

func (s *session) render(template string) string {
	return placeholder.ReplaceAllStringFunc(template, func(m string) string { return s.fields[m[1:len(m)-1]] })
}

// Cashout is a tiny cash-out flow for demos and tests: login, home, cash out, success.
var Cashout = App{
	Start: "login",
	Screens: map[string][]Element{
		"login": {
			{TestID: "title", Role: driver.Text, Text: "Welcome to Demo"},
			{TestID: "phone_input", Role: driver.TextField, Text: "Phone number"},
			{TestID: "continue_button", Role: driver.Button, Text: "Continue", GoesTo: "home"},
		},
		"home": {
			{TestID: "balance", Role: driver.Text, Text: "Balance AED 500"},
			{TestID: "cashout_button", Role: driver.Button, Text: "Cash out", GoesTo: "cashout"},
			{TestID: "send_button", Role: driver.Button, Text: "Send money"},
		},
		"cashout": {
			{TestID: "title", Role: driver.Text, Text: "Cash out to bank"},
			{TestID: "amount_input", Role: driver.TextField, Text: "Amount"},
			{TestID: "confirm_cashout", Role: driver.Button, Text: "Cash out now", GoesTo: "success"},
		},
		"success": {
			{TestID: "success_title", Role: driver.Text, Text: "Cash out of AED {amount_input} is on its way"},
			{TestID: "done_button", Role: driver.Button, Text: "Done", GoesTo: "home"},
		},
	},
}
