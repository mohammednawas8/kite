package reporter

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mohammednawas8/kite/internal/executor"
	"github.com/mohammednawas8/kite/internal/verdict"
)

func contains(t *testing.T, html string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(html, p) {
			t.Errorf("missing %s", p)
		}
	}
}

func TestDevices(t *testing.T) {
	page := func(a, b string) string {
		return summaryPage("/r", []Run{{Key: "a", Device: a, Dir: "/r/a"}, {Key: "b", Device: b, Dir: "/r/b"}})
	}
	contains(t, page("emulator-5554", "emulator-5556"), "<th>Device</th>", "emulator-5556", "href='b/report.html'")
	if strings.Contains(page("Pixel_8", "Pixel_8"), "Device") {
		t.Error("one device needs no column")
	}
	contains(t, testPage(&Run{Device: "emulator-5556"}), "emulator-5556")
}

const instructions = `# Test:
- **Home Screen**: Verify Home screen is displayed, tap Get Paid button on the bottom tab bar
- **Enter Request Amount**: Enter "500" in the Amount to request field by tapping the on-screen keypad keys 5, 0, 0 one at a time
- **Proceed to Confirmation**: Tap the arrow right button at the bottom right of the screen
- **Confirm Request**: Tap Confirm & request button
- **Request Success**: Verify Request sent! screen is displayed showing Total, AED 500`

func TestTheFailedStepsInstructionIsALink(t *testing.T) {
	passed := executor.Step{Index: 10, Goal: "Enter 500 in the Amount to request field by tapping keys 5, 0, 0", ExpectedOutcome: "The amount field displays 500 AED.", Verdict: verdict.Passed}
	failed := executor.Step{Index: 11, Goal: "Tap the arrow right button at the bottom right of the screen.", ExpectedOutcome: "Confirmation screen is displayed showing request details and a Confirm & request button.", Verdict: verdict.Failed}
	html := testPage(&Run{Instructions: instructions, Steps: []executor.Step{passed, failed}, Dir: t.TempDir()})
	links := regexp.MustCompile(`<a class=failpart href='#step-11'[^>]*>([^<]*)</a>`).FindAllStringSubmatch(html, -1)
	if len(links) != 1 || !strings.Contains(links[0][1], "Proceed to Confirmation") {
		t.Errorf("only the matching line is marked: %q", links)
	}
	contains(t, html, "<tr id='step-11' class=failed-step>", "Major:</b> expected outcome not reached")
	if strings.Contains(testPage(&Run{Instructions: instructions, Steps: []executor.Step{passed}}), "class=failpart") {
		t.Error("a passing run highlights nothing")
	}
}

func TestMinorAndMajorIssues(t *testing.T) {
	html := testPage(&Run{Steps: []executor.Step{
		{Index: 6, Verdict: verdict.Passed, Warnings: []string{"No 'Request from' <heading>."}},
		{Index: 7, Verdict: verdict.Failed, Note: "stuck"},
	}})
	contains(t, html, "<div class=minor role=note><b>&#9888; Minor:</b> No &#39;Request from&#39; &lt;heading&gt;.</div>",
		"<span class='badge WARN'>&#9888; 1 minor issue</span>", "<div class=major><b>Major:</b> stuck</div>")
}

func TestLongDeviceLogsAreCut(t *testing.T) {
	dir := t.TempDir()
	log := "first line\n" + strings.Repeat("x", maxEmbeddedLog-5) + "\nlast </textarea> line\n"
	if err := os.WriteFile(filepath.Join(dir, "device.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	html := testPage(&Run{Dir: dir})
	contains(t, html, "Only the last 3 MB is shown", "<textarea id=log-data hidden>last &lt;/textarea&gt; line")
}

// ran writes one test's report the way a runner does: <runner>/<timestamp>/<key>-android/report.json.
func ran(t *testing.T, root, runner, key string, v verdict.Verdict, startedAt string) string {
	t.Helper()
	dir := filepath.Join(root, runner, "20261221-100000", key+"-android")
	if err := Write(Run{Key: key, Name: "Test " + key, Verdict: v, StartedAt: startedAt, Dir: dir, Attempt: 1, Millis: 60_000}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "video.mp4"), []byte(key+" on "+runner), 0o644); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, runner)
}

func verdicts(runs []Run) map[string]verdict.Verdict {
	m := map[string]verdict.Verdict{}
	for _, r := range runs {
		m[r.Key] = r.Verdict
	}
	return m
}

func TestMerge(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(root, "merged")
	inputs := []string{
		ran(t, root, "r1", "login", verdict.Passed, "2026-12-21T10:00:00.000Z"),
		ran(t, root, "r2", "cashout", verdict.Failed, "2026-12-21T10:00:05.000Z"),
	}
	got, err := Merge(inputs, out, map[string]string{"login": "Test login", "cashout": "Test cashout", "lost": "Test lost"}, "android")
	if err != nil {
		t.Fatal(err)
	}
	v := verdicts(got)
	if len(v) != 3 || v["login"] != verdict.Passed || v["cashout"] != verdict.Failed || v["lost"] != verdict.InfraError {
		t.Errorf("a test that no runner finished is an infra error, never missing: %v", v)
	}
	if video, _ := os.ReadFile(filepath.Join(out, "cashout-android/video.mp4")); string(video) != "cashout on r2" {
		t.Errorf("the evidence is copied along: %q", video)
	}
	index, _ := os.ReadFile(filepath.Join(out, "index.html"))
	contains(t, string(index), "cashout-android/report.html", "1 / 3 passed", "No runner finished this test")
}

func TestMergeTakesTheLatestRunOfATest(t *testing.T) {
	root := t.TempDir()
	first := ran(t, root, "r1", "login", verdict.InfraError, "2026-12-21T10:00:00.000Z")
	second := ran(t, root, "r2", "login", verdict.Passed, "2026-12-21T10:03:00.000Z")
	got, err := Merge([]string{second, first}, filepath.Join(root, "merged"), map[string]string{"login": "x"}, "android")
	if err != nil || len(got) != 1 || got[0].Verdict != verdict.Passed {
		t.Errorf("whatever order the folders come in: %v, %v", verdicts(got), err)
	}
	if kept, _ := filepath.Glob(filepath.Join(root, "merged/*/report.json")); len(kept) != 2 {
		t.Errorf("both reports are kept: %v", kept)
	}
}
