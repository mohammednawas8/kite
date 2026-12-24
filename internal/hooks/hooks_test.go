package hooks

import (
	"strings"
	"testing"

	"github.com/mohammednawas8/kite/internal/spec"
)

func TestHooksGetParametersAndVariables(t *testing.T) {
	r := Runner{map[string]string{"h": `echo "{\"out\": \"$KITE_HOOK $KITE_PARAM_THE_AMOUNT $KITE_VAR_PHONE_NUMBER\", \"n\": 200, \"skipped\": [1]}"`, "json": `echo "$KITE_PARAMS"`}, t.TempDir()}
	vars := spec.Variables{"phone.number": "+971"}
	params := spec.Fields{{Name: "the-amount", Value: 500}, {Name: "to", Value: "{{phone.number}}"}}
	outcomes, err := r.Setup([]spec.HookCall{{Name: "h", Params: params}, {Name: "json", Params: params}}, vars)
	if err != nil {
		t.Fatal(err)
	}
	if vars["out"] != "h 500 +971" || vars["n"] != "200" || vars["to"] != "+971" || vars["the-amount"] != "500" {
		t.Errorf("variables: %v", vars)
	}
	if _, ok := vars["skipped"]; ok || outcomes[0].Message != "set [n, out]" {
		t.Errorf("only plain values become variables: %v, %s", vars, outcomes[0].Message)
	}
}

func TestChecksCompareByValue(t *testing.T) {
	r := Runner{map[string]string{"c": `echo '{"amount": 200.0, "text": "200", "on": true, "none": null, "transfer": {"status": "PENDING"}, "list": [5]}'`, "bad": "echo nope"}, t.TempDir()}
	good := spec.Fields{{Name: "amount", Value: 200}, {Name: "text", Value: 200}, {Name: "on", Value: true}, {Name: "none", Value: nil}, {Name: "transfer.status", Value: "{{want}}"}, {Name: "list.0", Value: 5}}
	bad := spec.Fields{{Name: "amount", Value: 300}, {Name: "on", Value: "yes"}, {Name: "gone", Value: "x"}, {Name: "transfer", Value: "PENDING"}}
	got, err := r.Checks([]spec.Check{{Hook: "c", Expect: good}, {Hook: "c", Expect: bad}, {Hook: "bad"}, {Hook: "missing"}}, spec.Variables{"want": "PENDING"})
	if err != nil {
		t.Fatal(err)
	}
	if !got[0].Passed {
		t.Errorf("should match: %q", got[0].Mismatches)
	}
	want := `amount: expected 300, got 200.0|on: expected yes, got true|gone: expected x, got nothing|transfer: expected PENDING, got {"status":"PENDING"}`
	if strings.Join(got[1].Mismatches, "|") != want {
		t.Errorf("mismatches: %q", got[1].Mismatches)
	}
	if got[2].Passed || !strings.Contains(got[2].Mismatches[0], "must print a JSON object") || !strings.Contains(got[3].Mismatches[0], "not registered") {
		t.Errorf("a check that can't run fails: %+v", got[2:])
	}
}
