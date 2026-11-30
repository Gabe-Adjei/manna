//go:build js && wasm

// Command wasm exposes the simulator to the browser as a global `gpusim` object.
// The dashboard runs the exact same Go scheduling code that runs in the cluster.
//
// Every function returns a JSON string; failures come back as {"error": "..."}.
package main

import (
	"encoding/json"
	"fmt"
	"syscall/js"

	"github.com/gabeadjei/gpu-scheduler/pkg/baseline"
	"github.com/gabeadjei/gpu-scheduler/pkg/core"
	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

// policyInfo describes a scheduler to the dashboard: its id, display title, and
// whether this build includes it.
type policyInfo struct {
	Name      string `json:"name"`
	Title     string `json:"title"`
	Available bool   `json:"available"`
}

// policies are the schedulers the dashboard can choose from.
var policies = []policyInfo{
	{Name: "kube-default", Title: "Default kube-scheduler", Available: true},
	{Name: "gpu-scheduler", Title: "gpu-scheduler", Available: true},
}

// newPolicy creates the named scheduler. seed only affects the default scheduler,
// which breaks ties at random like the real kube-scheduler.
func newPolicy(name string, seed uint64) (core.Policy, error) {
	switch name {
	case "kube-default":
		return baseline.NewKubeDefault(seed), nil
	case "gpu-scheduler":
		return core.NewScheduler(), nil
	}
	return nil, fmt.Errorf("policy %q is not available yet", name)
}

var (
	engines = map[int]*sim.Engine{}
	nextID  = 1
)

// toJSON encodes v as a JSON string for JavaScript, or an {"error": ...} object.
func toJSON(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return errJSON(err)
	}
	return string(b)
}

// errJSON wraps an error as {"error": "..."}, which the dashboard turns back into an exception.
func errJSON(err error) any {
	b, _ := json.Marshal(map[string]string{"error": err.Error()})
	return string(b)
}

// scenario finds a built-in scenario by name. "mixed" is generated from the seed and job count.
func scenario(name string, seed uint64, jobs int) (sim.Scenario, error) {
	if name == "mixed" {
		return sim.Mixed(seed, jobs), nil
	}
	for _, s := range sim.Scenarios() {
		if s.Name == name {
			return s, nil
		}
	}
	return sim.Scenario{}, fmt.Errorf("unknown scenario %q", name)
}

// engine looks up a running simulation by the numeric id the dashboard passes in.
func engine(args []js.Value) (*sim.Engine, error) {
	if len(args) < 1 {
		return nil, fmt.Errorf("missing engine id")
	}
	e, ok := engines[args[0].Int()]
	if !ok {
		return nil, fmt.Errorf("unknown engine id %d", args[0].Int())
	}
	return e, nil
}

// main registers the gpusim object on the page and then blocks forever, because the
// Go functions must stay alive for JavaScript to call them.
func main() {
	api := map[string]any{
		// scenarios() -> [{name, title, description, jobs}]
		"scenarios": js.FuncOf(func(js.Value, []js.Value) any { return toJSON(sim.Scenarios()) }),
		// policies() -> [{name, title, available}]
		"policies": js.FuncOf(func(js.Value, []js.Value) any { return toJSON(policies) }),
		// create(scenario, policy, seed, mixedJobs) -> {id}
		"create": js.FuncOf(func(_ js.Value, args []js.Value) any {
			if len(args) < 4 {
				return errJSON(fmt.Errorf("create(scenario, policy, seed, mixedJobs[, rackPenalty])"))
			}
			seed := uint64(args[2].Int())
			sc, err := scenario(args[0].String(), seed, args[3].Int())
			if err != nil {
				return errJSON(err)
			}
			p, err := newPolicy(args[1].String(), seed)
			if err != nil {
				return errJSON(err)
			}
			e, err := sim.New(sc.Nodes, sc.Jobs, p)
			if err != nil {
				return errJSON(err)
			}
			// Optional 5th argument: how much slower jobs split across racks run.
			if len(args) >= 5 && args[4].Type() == js.TypeNumber {
				if err := e.SetCrossRackPenalty(args[4].Float()); err != nil {
					return errJSON(err)
				}
			}
			id := nextID
			nextID++
			engines[id] = e
			return toJSON(map[string]int{"id": id})
		}),
		// step(id) -> Frame, plus done
		"step": js.FuncOf(func(_ js.Value, args []js.Value) any {
			e, err := engine(args)
			if err != nil {
				return errJSON(err)
			}
			f := e.Step()
			return toJSON(struct {
				sim.Frame
				Done bool `json:"done"`
			}{f, e.Done()})
		}),
		// summary(id) -> Summary
		"summary": js.FuncOf(func(_ js.Value, args []js.Value) any {
			e, err := engine(args)
			if err != nil {
				return errJSON(err)
			}
			return toJSON(e.Summary())
		}),
		// dispose(id) frees an engine.
		"dispose": js.FuncOf(func(_ js.Value, args []js.Value) any {
			if len(args) > 0 {
				delete(engines, args[0].Int())
			}
			return nil
		}),
	}
	js.Global().Set("gpusim", js.ValueOf(api))
	js.Global().Call("dispatchEvent", js.Global().Get("Event").New("gpusim-ready"))
	select {} // keep the Go runtime alive for callbacks
}
