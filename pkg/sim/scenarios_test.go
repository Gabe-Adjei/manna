package sim_test

// Tests that the mixed workload generator hits the load it is asked for.

import (
	"math"
	"testing"

	"github.com/gabeadjei/gpu-scheduler/pkg/sim"
)

// The work that arrives should match the requested load: GPU-ticks asked for,
// divided by GPU-ticks the cluster can deliver over the same time span.
func TestMixedHitsTargetLoad(t *testing.T) {
	for _, load := range []float64{0.5, 0.85, 1.2} {
		s := sim.MixedAtLoad(1, 5000, load)
		var work float64
		for _, j := range s.Jobs {
			work += float64(j.GPUs() * j.Duration)
		}
		span := float64(s.Jobs[len(s.Jobs)-1].Arrival)
		var capacity float64
		for _, n := range s.Nodes {
			capacity += float64(n.Capacity.GPU)
		}
		if got := work / (span * capacity); math.Abs(got-load)/load > 0.05 {
			t.Errorf("asked for load %.2f, got %.3f", load, got)
		}
	}
}
