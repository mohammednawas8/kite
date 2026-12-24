package models

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/jsonv"
	"github.com/mohammednawas8/kite/internal/spec"
)

var (
	step       = spec.Step{Index: 1, Goal: "Tap Continue", ExpectedOutcome: "Home screen is shown"}
	empty      = &driver.Screen{}
	thresholds = spec.Thresholds{Pass: 0.95, Fail: 0.2}
	scoreReq   = ScoreRequest{Step: step, Before: empty, After: empty}
)

func screenOf(texts ...string) *driver.Screen {
	s := &driver.Screen{}
	for _, text := range texts {
		s.Elements = append(s.Elements, driver.Element{Ref: "@e", Role: driver.Text, Text: text})
	}
	return s
}

// scripted replies with each text in turn and records what it was asked.
type scripted struct {
	replies          []string
	systems, prompts []string
}

func (s *scripted) Model() string { return "test" }
func (s *scripted) Complete(system, prompt string, _ []byte, _ int) (string, error) {
	s.systems, s.prompts = append(s.systems, system), append(s.prompts, prompt)
	return s.replies[len(s.prompts)-1], nil
}

func decide(t *testing.T, reply string) Decision {
	t.Helper()
	screen := &driver.Screen{Elements: []driver.Element{{Ref: "@e1", Role: driver.Text, Text: "0", TestID: "key0"}}}
	d, err := (&LLM{Client: &scripted{replies: []string{reply}}}).Decide(DecisionRequest{Step: step, Screen: screen})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDecisions(t *testing.T) {
	d := decide(t, "Sure:\n```json\n"+`{"action":"tap","ref":"@e1","more_refs":["@e1","e1","@e1"],"confidence":0.9}`+"\n```")
	if d.Action == nil || d.Action.Target != "@e1" || !slices.Equal(d.Action.More, []string{"@e1", "@e1", "@e1"}) || d.Confidence != 0.9 {
		t.Errorf("more_refs become extra keys of the same tap: %+v", d)
	}
	if d = decide(t, `{"action":"tap","ref":"@e1","more_refs":["@e1","@e99","@e1"]}`); len(d.Action.More) != 1 {
		t.Errorf("extra keys stop at the first ref that is not on screen: %+v", d.Action)
	}
	if d = decide(t, `{"action":"tap","ref":"@e1","more_refs":["`+strings.Repeat(`@e1","`, 30)+`@e1"]}`); len(d.Action.More) != maxMoreRefs {
		t.Errorf("at most %d extra keys: %d", maxMoreRefs, len(d.Action.More))
	}
	if d = decide(t, `{"action":"tap","ref":"@e99","confidence":0.9}`); d.Action != nil || d.Confidence != 0 {
		t.Errorf("a made-up ref is no action: %+v", d)
	}
	if d = decide(t, `{"action":"done","confidence":1.4}`); !d.Done || d.Confidence != 1 {
		t.Errorf("%+v", d)
	}
	if d = decide(t, `{"action":"scroll","direction":"sideways"}`); d.Action.Direction != "down" || d.Confidence != 0.5 {
		t.Errorf("%+v", d)
	}
}

func TestLLMScore(t *testing.T) {
	score := func(reply string) Score {
		s, err := (&LLM{Client: &scripted{replies: []string{reply}}}).Score(scoreReq)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	minor := score(`{"goal_achieved":0.98,"critical_mismatch":false,"detail_mismatches":["No 'Request from' heading."," "],"reasoning":"shown"}`)
	if minor.Probability != 0.98 || !slices.Equal(minor.MinorIssues, []string{"No 'Request from' heading."}) {
		t.Errorf("minor issues don't lower the score: %+v", minor)
	}
	if major := score(`{"goal_achieved":0.9,"critical_mismatch":true,"detail_mismatches":[]}`); major.Probability > 0.2 {
		t.Errorf("a critical mismatch fails the step however sure the model is: %+v", major)
	}
}

const (
	brokenReply = `{"goal_achieved":1.0,"reasoning":"shows the number "+971 55 376 2010" populated."}`
	goodReply   = `{"goal_achieved":1.0,"reasoning":"shows the number '+971 55 376 2010' populated."}`
)

func TestBrokenJSONIsAskedForOnceMore(t *testing.T) {
	client := &scripted{replies: []string{brokenReply, goodReply}}
	if s, err := (&LLM{Client: client}).Score(scoreReq); err != nil || s.Probability != 1 {
		t.Fatalf("%+v, %v", s, err)
	}
	if len(client.prompts) != 2 || !strings.Contains(client.prompts[1], "not valid JSON") || !strings.Contains(client.prompts[1], brokenReply) {
		t.Errorf("the broken reply is quoted back: %q", client.prompts)
	}
	if !strings.Contains(client.systems[0], "never put a raw double quote inside a string") {
		t.Error("every JSON prompt carries the strict output rules")
	}
	_, err := (&LLM{Client: &scripted{replies: []string{brokenReply, brokenReply}}}).Score(scoreReq)
	var modelError *Error
	if !errors.As(err, &modelError) {
		t.Errorf("two invalid replies in a row are a model error: %v", err)
	}
}

func TestScorerSeesTheScreensPassedThrough(t *testing.T) {
	client := &scripted{replies: []string{goodReply}}
	(&LLM{Client: client}).Score(ScoreRequest{Step: step, Before: screenOf("Insertion Sort"), After: screenOf("Heap Sort"),
		ActionsTaken: []string{"scroll down"}, Seen: []*driver.Screen{screenOf("Bubble Sort", "Quick Sort"), screenOf("Merge Sort")}})
	want := "Screens seen during this step, oldest first (text only):\nScreen 1: Bubble Sort | Quick Sort\nScreen 2: Merge Sort\n\nScreen elements after"
	if !strings.Contains(client.prompts[0], want) {
		t.Error(client.prompts[0])
	}
	if got := scoreReq.renderSeen(); got != "" {
		t.Errorf("nothing seen adds nothing: %q", got)
	}
}

func TestPlanIsCreditedToThePlannerModel(t *testing.T) {
	planner := &geminiClient{model: "planner"}
	if l := (&LLM{Client: &scripted{}, PlannerClient: planner}); l.PlannerID() != "llm:planner" || l.ID() != "llm:test" {
		t.Error(l.PlannerID(), l.ID())
	}
}

// fixed is a decider and scorer that always answers the same.
type fixed struct {
	id     string
	p      float64
	costly bool
	minor  []string
	err    error
	calls  int
}

func (f *fixed) ID() string   { return f.id }
func (f *fixed) Costly() bool { return f.costly }
func (f *fixed) Decide(DecisionRequest) (Decision, error) {
	f.calls++
	return Decision{Action: &driver.Action{Kind: driver.Tap, Target: "@e1"}, Confidence: f.p, Model: f.id}, f.err
}
func (f *fixed) Score(ScoreRequest) (Score, error) {
	f.calls++
	return Score{Probability: f.p, Model: f.id, MinorIssues: f.minor}, f.err
}

func TestRouterDecide(t *testing.T) {
	llm := &fixed{id: "llm", p: 0.9, costly: true}
	r := Router{Decider: &fixed{id: "cheap", p: 0.9}, FallbackDecider: llm}
	if got, err := r.Decide(DecisionRequest{}, &Budget{Max: 5}); err != nil || got.Escalated || llm.calls != 0 {
		t.Errorf("confident decisions are not escalated: %+v, %v", got, err)
	}
	budget := &Budget{Max: 5}
	r.Decider = &fixed{id: "cheap", p: 0.3}
	if got, err := r.Decide(DecisionRequest{}, budget); err != nil || !got.Escalated || got.Value.Model != "llm" || budget.Used != 1 {
		t.Errorf("unsure ones go to the fallback and count against the budget: %+v, %v", got, err)
	}
	r = Router{Decider: llm}
	budget = &Budget{Max: 1}
	r.Decide(DecisionRequest{}, budget)
	_, err := r.Decide(DecisionRequest{}, budget)
	var broke *BudgetError
	if !errors.As(err, &broke) {
		t.Errorf("the budget stops paid calls: %v", err)
	}
}

func TestRouterScore(t *testing.T) {
	for name, c := range map[string]struct {
		primary   *fixed
		want      string
		escalated bool
		note      string
	}{
		"clear pass":   {&fixed{id: "jev", p: 0.97}, "jev", false, ""},
		"clear fail":   {&fixed{id: "jev", p: 0.05}, "jev", false, ""},
		"in between":   {&fixed{id: "jev", p: 0.6}, "llm", true, "jev scored 0.60, between the thresholds"},
		"out of order": {&fixed{id: "jev", err: errorf("no key")}, "llm", true, "jev failed: no key"},
	} {
		r := Router{Scorer: c.primary, FallbackScorer: &fixed{id: "llm", p: 0.99, costly: true}, Thresholds: thresholds}
		got, err := r.Score(scoreReq, &Budget{Max: 5})
		if err != nil || got.Value.Model != c.want || got.Escalated != c.escalated || got.PrimaryNote != c.note {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestCheapPreCheck(t *testing.T) {
	llm := &fixed{id: "llm", p: 0.99, costly: true}
	r := Router{Scorer: &fixed{id: "jev", p: 0.5}, FallbackScorer: llm, Thresholds: thresholds}
	if got := r.ScoreIfCheap(scoreReq); got == nil || got.Probability != 0.5 || llm.calls != 0 {
		t.Errorf("an in-between score is not escalated: %+v", got)
	}
	r.Scorer = llm
	if r.ScoreIfCheap(scoreReq) != nil || llm.calls != 0 {
		t.Error("a paid scorer is not asked")
	}
}

func TestMinorIssueKeepsThePassAndTheLLMOnlyWordsIt(t *testing.T) {
	llm := &fixed{id: "llm", p: 0.1, costly: true, minor: []string{"The heading is missing."}}
	r := Router{Scorer: &fixed{id: "jev", p: 0.97, minor: []string{undescribedGap}}, FallbackScorer: llm, Thresholds: thresholds}
	got, _ := r.Score(scoreReq, &Budget{Max: 5})
	if got.Value.Probability != 0.97 || got.Escalated || !slices.Equal(got.Value.MinorIssues, llm.minor) {
		t.Errorf("%+v", got)
	}
	r.Scorer = &fixed{id: "jev", p: 0.97}
	if r.Score(scoreReq, &Budget{Max: 5}); llm.calls != 1 {
		t.Error("no minor issue, no extra LLM call")
	}
}

// server answers every request with reply and records the last one.
func server(t *testing.T, reply string) (url string, last func() (*http.Request, jsonv.V)) {
	var req *http.Request
	var body jsonv.V
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text, _ := io.ReadAll(r.Body)
		req = r
		body, _ = jsonv.Parse(string(text))
		io.WriteString(w, reply)
	}))
	t.Cleanup(s.Close)
	return s.URL, func() (*http.Request, jsonv.V) { return req, body }
}

func TestAnthropicClient(t *testing.T) {
	url, last := server(t, `{"content":[{"type":"text","text":"{\"a\":"},{"type":"other"},{"type":"text","text":"1}"}]}`)
	got, err := (&anthropicClient{"k", "claude-test", url}).Complete("be brief", "what now?", []byte{1, 2, 3}, 100)
	if err != nil || got != `{"a":1}` {
		t.Fatal(got, err)
	}
	req, body := last()
	content := body.Get("messages", "0", "content")
	if req.URL.Path != "/v1/messages" || req.Header.Get("x-api-key") != "k" || body.Get("system").Text("") != "be brief" ||
		content.Get("0", "source", "data").Text("") != "AQID" || content.Get("1", "text").Text("") != "what now?" || body.Get("max_tokens").Float(0) != 1124 {
		t.Error(body)
	}
}

func TestGeminiClient(t *testing.T) {
	url, last := server(t, `{"candidates":[{"content":{"parts":[{"text":"hmm","thought":true},{"text":"{\"a\":"},{"text":"1}"}]},"finishReason":"STOP"}]}`)
	got, err := (&geminiClient{"k", "gemini-test", url}).Complete("be brief", "what now?", []byte{1, 2, 3}, 100)
	if err != nil || got != `{"a":1}` {
		t.Fatal(got, err)
	}
	req, body := last()
	parts := body.Get("contents", "0", "parts")
	if req.URL.Path != "/v1beta/models/gemini-test:generateContent" || req.Header.Get("x-goog-api-key") != "k" ||
		body.Get("systemInstruction", "parts", "0", "text").Text("") != "be brief" || parts.Get("0", "inlineData", "data").Text("") != "AQID" ||
		parts.Get("1", "text").Text("") != "what now?" || body.Get("generationConfig", "maxOutputTokens").Float(0) <= 100 {
		t.Error(body)
	}
	url, _ = server(t, `{"candidates":[{"finishReason":"MAX_TOKENS"}]}`)
	if _, err := (&geminiClient{"k", "g", url}).Complete("s", "p", nil, 1); err == nil || !strings.Contains(err.Error(), "MAX_TOKENS") {
		t.Errorf("an empty reply names the finish reason: %v", err)
	}
}

func TestJev(t *testing.T) {
	url, last := server(t, `{"answers":{"q0":{"type":"noul","noul":0.97},"q1":{"type":"noul","noul":0.2}}}`)
	var shot bytes.Buffer
	png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 1344, 2992)))
	j := &Jev{Endpoint: url, APIKey: "k", Model: "jev-test"}
	got, err := j.Score(ScoreRequest{Step: step, After: &driver.Screen{Screenshot: shot.Bytes()}})
	if err != nil || got.Probability != 0.97 || !slices.Equal(got.MinorIssues, []string{undescribedGap}) {
		t.Fatalf("a step that reached its purpose but is not an exact match has a minor issue: %+v, %v", got, err)
	}
	req, body := last()
	if req.Header.Get("Authorization") != "Bearer k" || req.Header.Get("TypeSafe-Danger-Zone-Images") != "true" || body.Get("model").Text("") != "jev-test" ||
		body.Get("questions", "q0", "type").Text("") != "noul" || body.Get("questions", "q1", "instructions").Text("") != jevExact {
		t.Error(body.Get("questions"), req.Header)
	}
	data, _ := base64.StdEncoding.DecodeString(body.Get("assets", jevImage, "data_base64").Text(""))
	if sent, err := png.Decode(bytes.NewReader(data)); err != nil || sent.Bounds().Size() != image.Pt(672, 1496) {
		t.Errorf("the screenshot goes out scaled down: %v", err)
	}
	if _, err = j.Score(scoreReq); err != nil {
		t.Fatal(err)
	}
	if req, body = last(); req.Header.Get("TypeSafe-Danger-Zone-Images") != "" || body.Get("assets").Exists() {
		t.Error("no image, no header")
	}
	if _, err := (&Jev{}).Score(scoreReq); err == nil || !strings.Contains(err.Error(), "key is not set") {
		t.Error(err)
	}
}

func TestRetries(t *testing.T) {
	waitsFor := func(statuses ...int) (waits []time.Duration, err error) {
		sleep = func(d time.Duration) { waits = append(waits, d) }
		defer func() { sleep = time.Sleep }()
		calls := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls++; calls <= len(statuses) {
				w.WriteHeader(statuses[calls-1])
			}
			io.WriteString(w, "{}")
		}))
		defer s.Close()
		_, err = post(s.URL, nil, object{}, time.Minute)
		return
	}
	waits, err := waitsFor(429, 429, 429)
	if total := waits[0] + waits[1] + waits[2]; err != nil || total <= time.Minute {
		t.Errorf("a rate limit is waited out for longer than a per-minute window: %v, %v", waits, err)
	}
	if waits, err = waitsFor(500, 503); err != nil || !slices.Equal(waits, []time.Duration{time.Second, 2 * time.Second}) {
		t.Errorf("a server error keeps the short backoff: %v, %v", waits, err)
	}
	if waits, err = waitsFor(500, 500, 500, 500); err == nil || len(waits) != 3 {
		t.Errorf("it gives up: %v, %v", waits, err)
	}
	if waits, err = waitsFor(400); err == nil || len(waits) != 0 {
		t.Errorf("a bad request is not retried: %v, %v", waits, err)
	}
}
