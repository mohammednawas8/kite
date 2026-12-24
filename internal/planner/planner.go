// Package planner turns a test's instructions into steps. Plans are saved next to the test and reused, so the model
// only runs when a test is new or its instructions changed.
package planner

import (
	"path/filepath"
	"slices"

	"github.com/mohammednawas8/kite/internal/models"
	"github.com/mohammednawas8/kite/internal/spec"
)

type Planner struct {
	Model models.Planner
	// Dir holds the plans of tests that have no file of their own.
	Dir string
}

// PlanFor returns the test's plan and why it was made or reused.
func (p *Planner) PlanFor(test *spec.Test, appVersion string, knownVariables []string, force bool) (*spec.Plan, string, error) {
	dir := p.Dir
	if test.Source != "" {
		dir = filepath.Dir(test.Source)
	}
	hash := spec.HashInstructions(test.Instructions)
	saved, err := spec.ReadPlan(dir, test.Key)
	if err != nil {
		return nil, "", err
	}
	reason := ""
	switch {
	case force:
		reason = "re-plan requested"
	case saved == nil:
		reason = "no saved plan"
	case saved.InstructionsHash != hash:
		reason = "instructions changed"
	default:
		return saved, "saved plan", nil
	}

	steps, err := p.Model.Plan(test.Name, test.Instructions, knownVariables)
	if err != nil {
		return nil, "", err
	}
	if len(steps) == 0 {
		return nil, "", spec.Errorf("Planner returned no steps for %s", test.Key)
	}
	for _, s := range steps {
		for _, name := range spec.VariablesIn(s.InputText + " " + s.Goal) {
			if !slices.Contains(knownVariables, name) {
				return nil, "", spec.Errorf("Plan for %s uses {{%s}}, which no setup hook provides", test.Key, name)
			}
		}
	}
	plan := &spec.Plan{TestKey: test.Key, InstructionsHash: hash, CreatedBy: p.Model.PlannerID(), Steps: steps}
	if appVersion != "" {
		plan.AppVersion = &appVersion
	}
	return plan, reason, plan.Write(dir)
}
