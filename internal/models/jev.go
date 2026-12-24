package models

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"strings"
	"time"

	"golang.org/x/image/draw"

	"github.com/mohammednawas8/kite/internal/driver"
)

// Jev scores steps through TypeSafe's System One API (POST /v1/systemone, https://docs.typesafe.ai/api). A yes/no
// question goes out as a "noul" question, whose answer is the calibrated probability of yes, never free text.
type Jev struct{ Endpoint, APIKey, Model string }

const (
	jevURL = "https://api.typesafe.ai/v1/systemone"
	// jevImage marks where the screenshot belongs in the text.
	jevImage = "[[SCREENSHOT]]"
	// jevMaxWidth: Jev refused a 1344x2992 and an 896-wide phone screenshot ("Invalid image dimensions") and took 672 wide.
	jevMaxWidth = 672

	jevPurpose = "Did this test step achieve its goal: did the action work, and is the app on the screen or in the state the goal leads to? " +
		"Judge from the screen after the actions; when the goal is a change, compare it with the screen before. " +
		"When the outcome is about content such as items in a list, it is reached if every part appeared on the screen before, a screen seen during this step or the screen after, even if never all at once: a scrolled list never shows everything together. " +
		"A section title, heading or label that the expected outcome names but that is missing or worded differently does not count against it, as long as this is the right screen. " +
		"Be strict about amounts, limits, error messages, money movement and security: if the expected outcome names one of those and it is absent or different, answer no."
	jevExact       = "Does the screen after the actions match the expected outcome exactly, including every label, text and detail it names?"
	undescribedGap = "The step achieved its purpose, but the screen does not match the expected outcome exactly."
)

func (j *Jev) ID() string   { return "jev" }
func (j *Jev) Costly() bool { return false } // Fractions of a cent per call; not counted against the LLM budget.

func (j *Jev) Score(r ScoreRequest) (Score, error) {
	var c strings.Builder
	if r.TestName != "" {
		fmt.Fprintf(&c, "Test: %s\n", r.TestName)
	}
	fmt.Fprintf(&c, "Step goal: %s\nExpected outcome: %s\nActions taken: %s\n", r.Step.Goal, r.Step.ExpectedOutcome, strings.Join(r.ActionsTaken, "; "))
	if r.Before != nil {
		fmt.Fprintf(&c, "Screen before:\n%s\n", r.Before.Render(driver.PromptElements))
	}
	// An outcome spread over several screens (a scrolled list) is only fully visible across all of them.
	if seen := r.renderSeen(); seen != "" {
		fmt.Fprintf(&c, "Screens seen during this step, oldest first; what they showed counts as seen in this step:\n%s\n", seen)
	}
	fmt.Fprintf(&c, "Screen after:\n%s\n", r.After.Render(driver.PromptElements))
	// The picture carries what the element list can't: ticks, colours, greyed-out buttons.
	if r.After.Screenshot != nil {
		c.WriteString("Screenshot after: " + jevImage)
	}
	answers, err := j.yesNo(c.String(), []string{jevPurpose, jevExact}, r.After.Screenshot)
	if err != nil {
		return Score{}, err
	}
	score := Score{Probability: answers[0], Model: j.ID()}
	// Purpose reached but not an exact match is a minor issue. Jev can't say what differs; the router asks the LLM for that.
	if answers[0] >= 0.5 && answers[1] < 0.5 {
		score.MinorIssues = []string{undescribedGap}
	}
	return score, nil
}

// yesNo is the probability of "yes" for each question, all asked over the same state in one request.
func (j *Jev) yesNo(state string, questions []string, screenshot []byte) ([]float64, error) {
	if strings.TrimSpace(j.APIKey) == "" {
		return nil, errorf("Jev API key is not set (models.jev.api_key_env, default JEV_API_KEY)")
	}
	asked := object{}
	for i, q := range questions {
		asked[fmt.Sprintf("q%d", i)] = object{"type": "noul", "instructions": q}
	}
	body := object{"model": j.Model, "state": state, "questions": asked}
	headers := map[string]string{"Authorization": "Bearer " + j.APIKey}
	if screenshot != nil {
		body["assets"] = object{jevImage: object{"type": "image", "format": "png", "data_base64": base64.StdEncoding.EncodeToString(fitForJev(screenshot))}}
		headers["TypeSafe-Danger-Zone-Images"] = "true"
	}
	url := j.Endpoint
	if url == "" {
		url = jevURL
	}
	reply, err := post(url, headers, body, 30*time.Second)
	if err != nil {
		return nil, err
	}
	answers := make([]float64, len(questions))
	for i := range questions {
		answer := reply.Get("answers", fmt.Sprintf("q%d", i), "noul")
		if !answer.IsNumber() {
			return nil, errorf("Jev reply had no 'noul' probability for question %d: %s", i+1, clip(reply.Get("answers").String(), 200))
		}
		answers[i] = answer.Float(0)
	}
	return answers, nil
}

// fitForJev scales a PNG down to jevMaxWidth; a smaller one, or bytes that aren't an image, pass through.
func fitForJev(shot []byte) []byte {
	source, _, err := image.Decode(bytes.NewReader(shot))
	if err != nil || source.Bounds().Dx() <= jevMaxWidth {
		return shot
	}
	size := source.Bounds().Size()
	scaled := image.NewRGBA(image.Rect(0, 0, jevMaxWidth, size.Y*jevMaxWidth/size.X))
	draw.Draw(scaled, scaled.Bounds(), image.Black, image.Point{}, draw.Src) // Opaque, so it is encoded without alpha.
	draw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), source, source.Bounds(), draw.Over, nil)
	var out bytes.Buffer
	if png.Encode(&out, scaled) != nil {
		return shot
	}
	return out.Bytes()
}
