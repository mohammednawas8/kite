// Package recorder keeps the evidence for one test run in its folder:
//   - steps/NN-before.png, NN-after.png   screenshots around each step
//   - actions.jsonl                       every action with its element, timing and video offset (for replay)
//   - screens/NN.txt                      the element list the model saw
//   - video.mp4                           the screen recording, when the driver supports it
//   - run.log                             Kite's own log of the run
package recorder

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
)

type Recorder struct {
	Dir        string
	VideoFiles []string

	recording    driver.Recording
	videoStarted time.Time
}

func New(dir string) (*Recorder, error) {
	return &Recorder{Dir: dir}, errors.Join(os.MkdirAll(filepath.Join(dir, "steps"), 0o755), os.MkdirAll(filepath.Join(dir, "screens"), 0o755))
}

func (r *Recorder) StartVideo(session driver.Session) {
	if r.recording = session.StartRecording(filepath.Join(r.Dir, "video.mp4")); r.recording != nil {
		r.videoStarted = time.Now()
	}
}

func (r *Recorder) StopVideo() {
	if r.recording == nil {
		return
	}
	r.VideoFiles = r.recording.Stop()
	r.recording = nil
	r.joinVideoParts()
}

// joinVideoParts: Android stops a screen recording after 180 seconds, so a longer test comes back as several files.
// Joins them into one video.mp4 with ffmpeg so the report's player and step links cover the whole run. Without ffmpeg
// the parts are kept and the report shows each one.
func (r *Recorder) joinVideoParts() {
	var parts, others []string
	for _, f := range r.VideoFiles {
		if strings.HasSuffix(f, ".mp4") {
			parts = append(parts, f)
		} else {
			others = append(others, f)
		}
	}
	if len(parts) < 2 {
		return
	}
	var list strings.Builder
	for _, p := range parts {
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		fmt.Fprintf(&list, "file '%s'\n", strings.ReplaceAll(abs, "'", `'\''`))
	}
	listFile, joined := filepath.Join(r.Dir, "video-parts.txt"), filepath.Join(r.Dir, "video-joined.mp4")
	defer os.Remove(listFile)
	defer os.Remove(joined)
	if os.WriteFile(listFile, []byte(list.String()), 0o644) != nil ||
		exec.Command("ffmpeg", "-y", "-v", "error", "-f", "concat", "-safe", "0", "-i", listFile, "-c", "copy", joined).Run() != nil {
		return
	}
	video := filepath.Join(r.Dir, "video.mp4")
	if os.Rename(joined, video) != nil {
		return
	}
	for _, p := range parts {
		if filepath.Clean(p) != filepath.Clean(video) {
			os.Remove(p)
		}
	}
	r.VideoFiles = slices.Concat([]string{video}, others)
}

// VideoOffset is the seconds since the video started, so the report can jump to the moment a step began. Nil without one.
func (r *Recorder) VideoOffset() *float64 {
	if r.videoStarted.IsZero() {
		return nil
	}
	seconds := time.Since(r.videoStarted).Seconds()
	return &seconds
}

// SaveScreen saves a screenshot and the element list. It returns the screenshot's path relative to Dir, or "".
func (r *Recorder) SaveScreen(step int, phase string, screen *driver.Screen) string {
	name := fmt.Sprintf("%02d-%s", step, phase)
	r.write(filepath.Join("screens", name+".txt"), []byte(screen.Render(500)))
	if screen.Screenshot == nil {
		return ""
	}
	shot := "steps/" + name + ".png"
	r.write(shot, screen.Screenshot)
	return shot
}

func (r *Recorder) write(name string, data []byte) {
	if err := os.WriteFile(filepath.Join(r.Dir, name), data, 0o644); err != nil {
		r.Log("could not save %s: %v", name, err)
	}
}

func (r *Recorder) appendTo(name, line string) {
	f, err := os.OpenFile(filepath.Join(r.Dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = f.WriteString(line + "\n")
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "kite: could not write %s: %v\n", name, err)
	}
}

// Log writes one timestamped line to run.log. Never pass secrets here.
func (r *Recorder) Log(format string, args ...any) {
	r.appendTo("run.log", time.Now().Format("15:04:05.000")+"  "+fmt.Sprintf(format, args...))
}

// Timed runs do, logs what it was, what came of it and how long it took, and returns its result.
func Timed[T any](r *Recorder, what string, describe func(T) string, do func() (T, error)) (T, error) {
	started := time.Now()
	result, err := do()
	ms := time.Since(started).Milliseconds()
	if err != nil {
		r.Log("%s FAILED after %d ms: %v", what, ms, err)
	} else {
		r.Log("%s (%d ms)", strings.TrimSpace(what+" "+describe(result)), ms)
	}
	return result, err
}

// Action is one line of actions.jsonl. Elements are stored by stable key (test id or role+text), never by ref.
type Action struct {
	Step        int      `json:"step"`
	Action      string   `json:"action"`
	ElementKey  string   `json:"elementKey,omitempty"`
	Text        string   `json:"text,omitempty"`
	Result      string   `json:"result"`
	Model       string   `json:"model"`
	Confidence  float64  `json:"confidence"`
	Escalated   bool     `json:"escalated"`
	At          string   `json:"at"`
	VideoOffset *float64 `json:"videoOffsetSeconds"`
	Millis      int64    `json:"durationMillis"`
}

func (r *Recorder) LogAction(a Action) {
	line, _ := json.Marshal(a)
	r.appendTo("actions.jsonl", string(line))
}

// Timestamp has a fixed width, so timestamps sort as text.
func Timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
