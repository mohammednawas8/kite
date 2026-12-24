package driver

import (
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"
)

// Screen is Kite's own view of a screen. Drivers translate their tool's output into it.
type Screen struct {
	Elements []Element
	// Screenshot is PNG bytes, or nil when none was captured.
	Screenshot []byte
	// A scrollable area on screen has more content above or below that scrolling would reveal.
	HiddenContentAbove, HiddenContentBelow bool
}

func (s *Screen) Find(ref string) *Element {
	for i := range s.Elements {
		if s.Elements[i].Ref == ref {
			return &s.Elements[i]
		}
	}
	return nil
}

func (s *Screen) visible() []Element {
	var out []Element
	for _, e := range s.Elements {
		if !e.Hidden {
			out = append(out, e)
		}
	}
	return out
}

// VisibleText is the text on the screen, for scoring.
func (s *Screen) VisibleText() []string {
	var out []string
	for _, e := range s.visible() {
		if strings.TrimSpace(e.Text) != "" {
			out = append(out, e.Text)
		}
	}
	return out
}

// Signature is an order-independent fingerprint of what is on screen, used to notice when the agent is stuck.
func (s *Screen) Signature() string {
	var lines []string
	for _, e := range s.visible() {
		lines = append(lines, fmt.Sprintf("%s|%s|%s|%s", e.Role, e.TestID, e.Text, e.State))
	}
	slices.Sort(lines)
	h := fnv.New128a()
	h.Write([]byte(strings.Join(lines, "\n")))
	// The picture too: a passcode pad fills its dots without changing a single element.
	h.Write([]byte{0})
	h.Write(s.Screenshot)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// PromptElements is how many elements a model is shown.
const PromptElements = 120

// Render is the compact text form used in model prompts: one line per actionable or text element.
func (s *Screen) Render(maxElements int) string {
	elements := s.visible()
	lines := make([]string, 0, len(elements))
	for _, e := range elements[:min(len(elements), maxElements)] {
		lines = append(lines, e.Describe())
	}
	return strings.Join(lines, "\n") + s.scrollHint()
}

func (s *Screen) scrollHint() string {
	var sides []string
	if s.HiddenContentBelow {
		sides = append(sides, "below")
	}
	if s.HiddenContentAbove {
		sides = append(sides, "above")
	}
	if len(sides) == 0 {
		return ""
	}
	return "\n(More content " + strings.Join(sides, " and ") + ": scroll to reveal it.)"
}

type Role string

const (
	Button    Role = "BUTTON"
	TextField Role = "TEXT_FIELD"
	Text      Role = "TEXT"
	Image     Role = "IMAGE"
	Switch    Role = "SWITCH"
	Checkbox  Role = "CHECKBOX"
	Link      Role = "LINK"
	List      Role = "LIST"
	Tab       Role = "TAB"
	Other     Role = "OTHER"
)

type Element struct {
	// Ref is the driver's address for the element, valid only for the screen it came from.
	Ref  string
	Role Role
	Text string
	// TestID is the Compose testTag, Android resource id or iOS accessibilityIdentifier: the stable way to find an element.
	TestID   string
	Disabled bool
	Hidden   bool
	Editable bool
	// State is "checked", "unchecked" or "selected" when the tool reports it; text-only models can't see a tick otherwise.
	State string
}

// StableKey survives a change of driver: store this in plans and replay logs, never the ref.
func (e *Element) StableKey() string {
	if e.TestID != "" {
		return "id:" + e.TestID
	}
	return strings.ToLower(string(e.Role)) + ":" + e.Text
}

func (e *Element) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] %s", e.Ref, e.Role)
	if strings.TrimSpace(e.Text) != "" {
		text := []rune(strings.ReplaceAll(e.Text, "\n", " "))
		fmt.Fprintf(&b, ` "%s"`, string(text[:min(len(text), 80)]))
	}
	if e.TestID != "" {
		b.WriteString(" id=" + e.TestID)
	}
	if e.Editable {
		b.WriteString(" editable")
	}
	if e.State != "" {
		b.WriteString(" " + e.State)
	}
	if e.Disabled {
		b.WriteString(" disabled")
	}
	return b.String()
}

type Kind string

const (
	Tap          Kind = "tap"
	TypeText     Kind = "type"
	Scroll       Kind = "scroll"
	PressBack    Kind = "back"
	PressEnter   Kind = "enter"
	OpenLink     Kind = "open_link"
	HideKeyboard Kind = "hide_keyboard"
	Wait         Kind = "wait"
)

// Action is one thing Kite can ask a device to do. Kind says which of the other fields matter.
type Action struct {
	Kind Kind
	// Target is the element's ref, for Tap and TypeText.
	Target string
	// More are further keys on the same screen tapped right after Target in one go, e.g. the other digits of a passcode.
	More []string
	// Text to type, for TypeText.
	Text string
	// Direction is up, down, left or right, for Scroll.
	Direction string
	// URL to open, for OpenLink.
	URL string
	// For is how long to Wait.
	For time.Duration
}

// Describe names the action in words, with its elements as shown on screen.
func (a Action) Describe(screen *Screen) string {
	target := func(ref string) string {
		if e := screen.Find(ref); e != nil {
			return e.Describe()
		}
		return ref
	}
	switch a.Kind {
	case Tap:
		text := "tap " + target(a.Target)
		for _, ref := range a.More {
			text += ", then " + target(ref)
		}
		return text
	case TypeText:
		return fmt.Sprintf(`type "%s" into %s`, a.Text, target(a.Target))
	case Scroll:
		return "scroll " + a.Direction
	case PressBack, PressEnter:
		return "press " + string(a.Kind)
	case OpenLink:
		return "open " + a.URL
	case HideKeyboard:
		return "hide keyboard"
	case Wait:
		return fmt.Sprintf("wait %dms", a.For.Milliseconds())
	}
	return string(a.Kind)
}
