package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/driver/fake"
	"github.com/mohammednawas8/kite/internal/models"
	"github.com/mohammednawas8/kite/internal/spec"
	"github.com/mohammednawas8/kite/internal/verdict"
)

const flow = "instructions: |-\n  Enter {{phone_number}} and tap Continue.\n  Tap Cash out.\n  Enter \"200\" and tap Cash out now.\n  Check that the screen shows AED 200.\n"

func parse(t *testing.T, text string) *spec.Test {
	t.Helper()
	test, err := spec.Parse(text, "")
	if err != nil {
		t.Fatal(err)
	}
	return test
}

func cashout(t *testing.T, extra string) *spec.Test {
	return parse(t, "key: cashout\nlabels: [android]\nsetup_hooks: [phone]\nteardown_hooks: [cleanup]\n"+flow+extra)
}

func hopeless(t *testing.T) *spec.Test {
	return parse(t, "key: wrong\nsetup_hooks: [phone]\ninstructions: Check that the screen shows Loan approved.")
}

func testRunner(t *testing.T, d driver.Driver, serial string) *TestRunner {
	t.Helper()
	dir := t.TempDir()
	c := &spec.Config{
		BaseDir: dir, TestsDir: dir, OutputDir: filepath.Join(dir, "out"), Thresholds: spec.Thresholds{Pass: 0.95, Fail: 0.2},
		Limits: spec.Limits{MaxActionsPerStep: 6, MaxStepsPerTest: 40, MaxLLMCallsPerTest: 30},
		Hooks: map[string]string{
			"phone": `echo '{"phone_number": "+971500000001", "api_token": "abcdefghij"}'`, "cleanup": "touch cleaned-up", "balance": `echo '{"available": 300}'`,
		},
	}
	c.App.ID, c.App.ReinstallEachTest = "com.example.demo", true
	set, err := models.Create(c, "heuristic")
	if err != nil {
		t.Fatal(err)
	}
	return &TestRunner{Config: c, Driver: d, Models: set, Progress: func(string) {}, Serial: serial}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestAPassingFlow(t *testing.T) {
	r := testRunner(t, fake.New(), "")
	out := r.Config.OutputDir
	run, err := r.Run(cashout(t, "checks:\n  - hook: balance\n    expect: { available: 300 }\n"), driver.Android, out, false, 1)
	if err != nil || run.Verdict != verdict.Passed || len(run.Steps) != 4 {
		t.Fatalf("%s %q %v", run.Verdict, run.Reasons, err)
	}
	if !strings.Contains(run.Steps[0].Goal, "+971500000001") {
		t.Errorf("{{phone_number}} was filled in: %s", run.Steps[0].Goal)
	}
	for _, file := range []string{"out/cashout-android/report.html", "out/cashout-android/actions.jsonl", "cashout.plan.yaml", "cleaned-up"} {
		if !exists(filepath.Join(r.Config.BaseDir, file)) {
			t.Errorf("%s is missing", file)
		}
	}
	report, _ := os.ReadFile(filepath.Join(out, "cashout-android/report.json"))
	if strings.Contains(string(report), "abcdefghij") || !strings.Contains(string(report), "abcdef… (hidden)") {
		t.Error("a hook's secrets must not land in the report")
	}
}

func TestAFailingCheckFailsTheTest(t *testing.T) {
	r := testRunner(t, fake.New(), "")
	run, err := r.Run(cashout(t, "checks:\n  - hook: balance\n    expect: { available: 999 }\n"), driver.Android, r.Config.OutputDir, false, 1)
	if err != nil || run.Verdict != verdict.Failed || !strings.Contains(run.Reasons[0], "available: expected 999") || run.Explanation == "" {
		t.Errorf("%s %q %q %v", run.Verdict, run.Reasons, run.Explanation, err)
	}
}

func TestABrokenSetupHookIsAnInfraError(t *testing.T) {
	r := testRunner(t, fake.New(), "")
	r.Config.Hooks["phone"] = "echo boom >&2; exit 3"
	run, err := r.Run(cashout(t, ""), driver.Android, r.Config.OutputDir, false, 1)
	if err != nil || run.Verdict != verdict.InfraError || !strings.Contains(run.Reasons[0], "exited with 3: boom") {
		t.Errorf("%s %q %v", run.Verdict, run.Reasons, err)
	}
	if !exists(filepath.Join(r.Config.BaseDir, "cleaned-up")) {
		t.Error("teardown still runs")
	}
}

func TestAStepThatNeverSucceedsStopsTheTest(t *testing.T) {
	r := testRunner(t, fake.New(), "")
	run, err := r.Run(hopeless(t), driver.Android, r.Config.OutputDir, false, 1)
	if err != nil || run.Verdict != verdict.Failed || len(run.Steps) != 1 || len(run.Reasons) != 1 {
		t.Errorf("%s %q %v", run.Verdict, run.Reasons, err)
	}
	if len(run.Steps[0].Actions) != 3 {
		t.Errorf("it stops once the screen has stayed the same over 3 actions: %+v", run.Steps[0].Actions)
	}
}

func TestRetries(t *testing.T) {
	r := testRunner(t, fake.New(), "")
	s := &Suite{Runners: []*TestRunner{r}, OutputDir: r.Config.OutputDir, Progress: r.Progress, Retries: 2}
	got, err := s.Run([]*spec.Test{hopeless(t), cashout(t, "")}, driver.Android)
	if err != nil {
		t.Fatal(err)
	}
	var attempts []string
	for _, run := range got.Runs {
		attempts = append(attempts, fmt.Sprint(run.Key, run.Attempt))
		if !exists(filepath.Join(run.Dir, "report.html")) {
			t.Errorf("each attempt keeps its report: %s", run.Dir)
		}
	}
	if strings.Join(attempts, " ") != "wrong1 wrong2 wrong3 cashout1" || len(got.Results) != 2 || got.Results[0].Verdict != verdict.Failed || got.Results[1].Verdict != verdict.Passed {
		t.Errorf("a failing test is retried, a passing one is not: %v", attempts)
	}
}

// counting is a fake device per session that counts how many sessions are open at once. Serial "dead" always fails.
type counting struct {
	*fake.Driver
	failOnStart int

	mu                           sync.Mutex
	starts, active, peak, closed int
	serials                      map[string]bool
}

type countedSession struct {
	driver.Session
	d *counting
}

func (d *counting) Start(device driver.Device, app driver.AppBuild) (driver.Session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.starts++; d.starts == d.failOnStart {
		return nil, errors.New("boom")
	}
	if device.Serial == "dead" {
		return nil, driver.Errorf("emulator went away")
	}
	if d.serials == nil {
		d.serials = map[string]bool{}
	}
	d.serials[device.Serial] = true
	d.active++
	d.peak = max(d.peak, d.active)
	s, err := d.Driver.Start(device, app)
	return &countedSession{s, d}, err
}

func (s *countedSession) LaunchApp() error {
	time.Sleep(100 * time.Millisecond)
	return s.Session.LaunchApp()
}
func (s *countedSession) Close() {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.active--
	s.d.closed++
}

func suite(t *testing.T, d *counting, serials ...string) *Suite {
	d.Driver = fake.New()
	s := &Suite{OutputDir: t.TempDir(), Progress: func(string) {}}
	for _, serial := range serials {
		s.Runners = append(s.Runners, testRunner(t, d, serial))
	}
	return s
}

func tests(t *testing.T, keys ...string) []*spec.Test {
	var list []*spec.Test
	for _, key := range keys {
		list = append(list, parse(t, "key: "+key+"\nsetup_hooks: [phone]\n"+flow))
	}
	return list
}

func summary(r SuiteResult) string {
	var parts []string
	for _, run := range r.Results {
		parts = append(parts, run.Key+":"+string(run.Verdict))
	}
	return strings.Join(parts, " ")
}

func TestWorkersShareTheTests(t *testing.T) {
	d := &counting{}
	got, err := suite(t, d, "one", "two").Run(tests(t, "a", "b", "c"), driver.Android)
	if err != nil || summary(got) != "a:PASSED b:PASSED c:PASSED" {
		t.Fatal(summary(got), err)
	}
	if d.starts != 3 || d.peak != 2 || len(d.serials) != 2 {
		t.Errorf("each test once, really parallel, both used: %d starts, %d at once, %v", d.starts, d.peak, d.serials)
	}
	d = &counting{}
	if suite(t, d, "one").Run(tests(t, "a", "b"), driver.Android); d.peak != 1 {
		t.Errorf("one worker runs one test at a time: %d", d.peak)
	}
}

func TestACrashInOneWorkerKeepsTheOtherTests(t *testing.T) {
	d := &counting{failOnStart: 2}
	_, err := suite(t, d, "one", "two").Run(tests(t, "a", "b", "c"), driver.Android)
	if err == nil || d.closed != 2 {
		t.Errorf("the two other tests still ran to the end: %d, %v", d.closed, err)
	}
}

func TestADeadDeviceHandsItsTestOver(t *testing.T) {
	for _, retries := range []int{0, 1} {
		d := &counting{}
		s := suite(t, d, "dead", "ok")
		s.Retries = retries
		got, err := s.Run(tests(t, "a", "b", "c", "d"), driver.Android)
		if err != nil || summary(got) != "a:PASSED b:PASSED c:PASSED d:PASSED" || d.starts > 5 {
			t.Errorf("the dead device tries one test at most: %s, %d starts, %v", summary(got), d.starts, err)
		}
	}
}

func TestTheLastDeviceKeepsGoing(t *testing.T) {
	got, err := suite(t, &counting{}, "dead").Run(tests(t, "a", "b"), driver.Android)
	if err != nil || summary(got) != "a:INFRA_ERROR b:INFRA_ERROR" {
		t.Error(summary(got), err)
	}
}

func TestReplacingDevices(t *testing.T) {
	for replacement, want := range map[string]string{"new": "a:PASSED b:PASSED", "dead": "a:INFRA_ERROR b:INFRA_ERROR"} {
		d, calls := &counting{}, 0
		s := suite(t, d, "dead")
		s.Replace = func(*TestRunner) *TestRunner { calls++; return testRunner(t, d, replacement) }
		got, err := s.Run(tests(t, "a", "b"), driver.Android)
		if err != nil || summary(got) != want || calls != 1 {
			t.Errorf("%s: %s, replaced %d times, %v", replacement, summary(got), calls, err)
		}
	}
}

type sharedQueue struct{ localQueue }

func (*sharedQueue) Shared() bool { return true }

func TestOnASharedQueueADeadRunnerStops(t *testing.T) {
	d, all := &counting{}, tests(t, "a", "b")
	queue := &sharedQueue{localQueue{waiting: slices.Clone(all)}}
	s := suite(t, d, "dead")
	s.Queue = queue
	got, err := s.Run(all, driver.Android)
	if err != nil || d.starts != 1 || len(got.Results) != 0 || len(queue.waiting) != 2 {
		t.Errorf("it gives its test back instead of failing them all: %d starts, %s, %d waiting, %v", d.starts, summary(got), len(queue.waiting), err)
	}
}

// github stands in for the git refs API: creating a ref that exists answers 422, as GitHub does.
func github(t *testing.T) string {
	var mu sync.Mutex
	refs := map[string]bool{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/repos/o/r/git/")
		switch r.Method {
		case "POST":
			var body struct{ Ref, SHA string }
			json.NewDecoder(r.Body).Decode(&body)
			if refs[body.Ref] || body.SHA != "abc123" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			refs[body.Ref] = true
			w.WriteHeader(http.StatusCreated)
		case "DELETE":
			delete(refs, path)
			w.WriteHeader(http.StatusNoContent)
		case "GET":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			found := []map[string]string{}
			for ref := range refs {
				if strings.HasPrefix(ref, "refs/"+strings.TrimPrefix(path, "matching-refs/")) {
					found = append(found, map[string]string{"ref": ref})
				}
			}
			slices.SortFunc(found, func(a, b map[string]string) int { return strings.Compare(a["ref"], b["ref"]) })
			from := min(len(found), (page-1)*100)
			json.NewEncoder(w).Encode(found[from:min(len(found), from+100)])
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestGitRefQueue(t *testing.T) {
	url := github(t)
	var list []*spec.Test
	for i := range 120 {
		list = append(list, &spec.Test{Key: fmt.Sprintf("t%d", i)})
	}
	queue := func(run string) *GitRefQueue {
		return &GitRefQueue{Tests: list, APIURL: url, Repository: "o/r", SHA: "abc123", Run: run, Token: "secret-token"}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	taken := map[string]int{}
	for range 3 {
		wg.Go(func() {
			for q := queue("77-1"); ; {
				test, err := q.Next()
				if err != nil {
					t.Error(err)
				}
				if test == nil {
					return
				}
				mu.Lock()
				taken[test.Key]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for key, n := range taken {
		if n != 1 {
			t.Errorf("%s was handed out %d times", key, n)
		}
	}
	if len(taken) != 120 {
		t.Errorf("every test is handed out, past the first page of 100 claims: %d", len(taken))
	}

	list = list[:1] // Another workflow run starts with no claims.
	first := queue("78-1")
	test, err := first.Next()
	if err != nil || test == nil {
		t.Fatal(test, err)
	}
	if err := first.GiveBack(test); err != nil {
		t.Fatal(err)
	}
	if again, _ := first.Next(); again != nil {
		t.Error("the runner whose device failed does not take the test again")
	}
	if other, _ := queue("78-1").Next(); other == nil {
		t.Error("another runner does")
	}
}

func TestPorts(t *testing.T) {
	got, err := freePorts("List of devices attached\nemulator-5554\tdevice\nemulator-5558\toffline\n", 3)
	if err != nil || !slices.Equal(got, []int{5556, 5560, 5562}) {
		t.Error(got, err)
	}
	if _, err := freePorts("", 66); err == nil {
		t.Error("there are 65 ports")
	}
}

func TestEmulatorCommand(t *testing.T) {
	want := "/sdk/emulator -avd Pixel_8 -read-only -port 5556 -no-snapshot-save -no-boot-anim"
	if got := strings.Join(emulatorCommand("/sdk/emulator", "Pixel_8", 5556, false), " "); got != want {
		t.Error(got)
	}
	if got := strings.Join(emulatorCommand("/sdk/emulator", "Pixel_8", 5556, true), " "); got != want+" -no-window -gpu swiftshader_indirect -noaudio -camera-back none" {
		t.Error(got)
	}
}

func TestAHangingCommandIsStopped(t *testing.T) {
	started := time.Now()
	if output(300*time.Millisecond, "sleep", "20"); time.Since(started) > 5*time.Second {
		t.Error("not stopped at its timeout")
	}
	if got := output(5*time.Second, "echo", "hi"); got != "hi\n" {
		t.Errorf("%q", got)
	}
}
