package core

// Tests for choosing which whole jobs to evict, written as small stories on the
// 4-machine, 2-rack test cluster.

import (
	"slices"
	"strings"
	"testing"
)

// runJob places a job with the given pods (node -> GPUs) on s.
func runJob(t *testing.T, s *Snapshot, id string, prio int32, created int64, pods map[string]int64) {
	t.Helper()
	nodes := make([]string, 0, len(pods))
	for n := range pods {
		nodes = append(nodes, n)
	}
	slices.Sort(nodes)
	for i, n := range nodes {
		tk := &Task{ID: id + "-" + string(rune('0'+i)), Job: id, Priority: prio, Created: created,
			Request: Resources{GPU: pods[n], MilliCPU: 1000, MemoryMB: 1000}}
		if err := s.Assign(tk, n); err != nil {
			t.Fatal(err)
		}
	}
}

// fitsGang is a FitTest for g with plain packing placement.
func fitsGang(g *Gang) FitTest {
	return func(s *Snapshot) (int, bool) {
		_, fitted, ok := PlaceGang(s.Clone(), g, pickPack)
		return fitted, ok
	}
}

// waiting is a gang of n pods with per GPUs each.
func waiting(n int, per int64) *Gang {
	var seq int64
	_, tasks := gang("p", n, per, 100, 10, &seq)
	j := &Job{ID: "p", Priority: 100, MinMember: n, Tasks: tasks}
	return &Gang{Job: j, Tasks: tasks}
}

func victimIDs(vs []*RunningJob) []string {
	var ids []string
	for _, v := range vs {
		ids = append(ids, v.ID)
	}
	slices.Sort(ids)
	return ids
}

// The urgent story: two 2x8 batch jobs fill the cluster and an urgent 2x8 job
// arrives. Evicting exactly one whole batch job makes room; the other is spared.
func TestEvictsExactlyOneWholeJob(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	runJob(t, s, "batch-a", 0, 0, map[string]int64{"n1": 8, "n2": 8})
	runJob(t, s, "batch-b", 0, 1, map[string]int64{"n3": 8, "n4": 8})
	vs, ok := ChooseVictims(s, RunningJobs(s), fitsGang(waiting(2, 8)), PriorityFirst)
	// Same priority and size, so the newer one (less work lost) goes.
	if got := victimIDs(vs); !ok || !slices.Equal(got, []string{"batch-b"}) {
		t.Errorf("victims = %v, ok = %v; want only batch-b", got, ok)
	}
}

// A big low-priority job is evicted before a small medium-priority one: priority
// comes first, even though evicting the small job would free fewer GPUs.
func TestLowerPriorityGoesFirstEvenIfBigger(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	runJob(t, s, "low-big", 0, 0, map[string]int64{"n1": 8, "n2": 8})
	runJob(t, s, "mid-small", 50, 0, map[string]int64{"n3": 8})
	runJob(t, s, "other", 50, 0, map[string]int64{"n4": 8})
	vs, ok := ChooseVictims(s, RunningJobs(s), fitsGang(waiting(1, 8)), PriorityFirst)
	if got := victimIDs(vs); !ok || !slices.Equal(got, []string{"low-big"}) {
		t.Errorf("victims = %v; want low-big (lowest priority), not a priority-50 job", got)
	}
}

// Placement counts, not just size. The waiting pod needs a whole machine. Evicting
// one small 2-GPU job anywhere frees too little; evicting "six" (6 GPUs on n1, which
// already has 2 free) empties n1 with fewer GPUs evicted than any 8-GPU job.
func TestChoosesTheMachineThatNeedsLeastEvicted(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	runJob(t, s, "six", 0, 0, map[string]int64{"n1": 6})
	runJob(t, s, "s1", 0, 0, map[string]int64{"n2": 2})
	runJob(t, s, "s2", 0, 0, map[string]int64{"n2": 2})
	runJob(t, s, "s3", 0, 0, map[string]int64{"n2": 2})
	runJob(t, s, "full3", 0, 0, map[string]int64{"n3": 8})
	runJob(t, s, "full4", 0, 0, map[string]int64{"n4": 8})
	vs, ok := ChooseVictims(s, RunningJobs(s), fitsGang(waiting(1, 8)), PriorityFirst)
	if got := victimIDs(vs); !ok || !slices.Equal(got, []string{"six"}) {
		t.Errorf("victims = %v; want only six (frees n1 with 6 GPUs evicted)", got)
	}
}

// Victims that turn out unnecessary are spared. A waiting 2x8 gang needs two whole
// machines; n1 and n2 each hold one 8-GPU job, n3 and n4 each hold four 2-GPU jobs.
// The greedy pass may pick a small job first, but the final answer evicts only the
// two 8-GPU jobs.
func TestUnneededVictimsAreSpared(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	runJob(t, s, "big1", 0, 0, map[string]int64{"n1": 8})
	runJob(t, s, "big2", 0, 0, map[string]int64{"n2": 8})
	for i, n := range []string{"n3", "n3", "n3", "n3", "n4", "n4", "n4", "n4"} {
		runJob(t, s, "small"+string(rune('a'+i)), 0, 5, map[string]int64{n: 2})
	}
	vs, ok := ChooseVictims(s, RunningJobs(s), fitsGang(waiting(2, 8)), PriorityFirst)
	if got := victimIDs(vs); !ok || !slices.Equal(got, []string{"big1", "big2"}) {
		t.Errorf("victims = %v; want big1 and big2 only", got)
	}
}

// If evicting every candidate still would not make room, nothing is evicted.
func TestNoVictimsWhenEvictionCannotHelp(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	runJob(t, s, "only", 0, 0, map[string]int64{"n1": 8})
	vs, ok := ChooseVictims(s, RunningJobs(s), fitsGang(waiting(5, 8)), PriorityFirst) // 40 GPUs > 32
	if ok || vs != nil {
		t.Errorf("victims = %v, ok = %v; want none", victimIDs(vs), ok)
	}
}

// A job whose pods span several machines is a single candidate: evicting it removes
// all of its pods.
func TestRunningJobsGroupsPodsByJob(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	runJob(t, s, "wide", 0, 0, map[string]int64{"n1": 4, "n3": 4})
	js := RunningJobs(s)
	if len(js) != 1 || len(js[0].Tasks) != 2 || js[0].GPUs() != 8 {
		t.Errorf("running jobs = %+v, want one job with 2 pods and 8 GPUs", js)
	}
	c := without(s, js)
	if c.Node("n1").Used.GPU != 0 || c.Node("n3").Used.GPU != 0 {
		t.Error("evicting the job left some of its pods behind")
	}
}

// Same story as TestLowerPriorityGoesFirstEvenIfBigger, with SizeFirst: the small
// priority-50 job is evicted (8 GPUs) instead of the big priority-0 one (16 GPUs).
func TestSizeFirstEvictsTheSmallerJob(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	runJob(t, s, "low-big", 0, 0, map[string]int64{"n1": 8, "n2": 8})
	runJob(t, s, "mid-small", 50, 0, map[string]int64{"n3": 8})
	runJob(t, s, "other", 50, 1, map[string]int64{"n4": 8})
	vs, ok := ChooseVictims(s, RunningJobs(s), fitsGang(waiting(1, 8)), SizeFirst)
	// Both priority-50 jobs are 8 GPUs; "other" is newer, so it goes.
	if got := victimIDs(vs); !ok || !slices.Equal(got, []string{"other"}) {
		t.Errorf("victims = %v; want other (an 8-GPU job), not low-big (16 GPUs)", got)
	}
}

// teamJob places a job of the given team and priority with pods (node -> GPUs).
func teamJob(t *testing.T, s *Snapshot, id, team string, prio int32, pods map[string]int64) {
	t.Helper()
	runJob(t, s, id, prio, 0, pods)
	for _, n := range s.Nodes {
		for _, tk := range n.Tasks() {
			if tk.Job == id {
				tk.Queue = team
			}
		}
	}
}

// teamGang is a waiting gang of n pods with per GPUs each, for team at priority.
func teamGang(id, team string, n int, per int64, prio int32) (*Gang, map[string]*Job) {
	var seq int64 = 100
	j, tasks := gang(id, n, per, prio, 10, &seq)
	j.Queue = team
	for _, tk := range tasks {
		tk.Queue = team
	}
	return &Gang{Job: j, Tasks: tasks}, map[string]*Job{id: j}
}

func evictedJobs(d Decision) []string {
	seen := map[string]bool{}
	for _, id := range d.Evictions {
		seen[id[:len(id)-2]] = true // task IDs are <job>-<n>
	}
	var out []string
	for j := range seen {
		out = append(out, j)
	}
	slices.Sort(out)
	return out
}

// Reclaim story: team-b borrows 8 GPUs beyond its half (24 of 32); team-a, owed 16,
// needs 2x8 with only n4 free. Evicting team-b's 8-GPU job y brings team-b back to
// exactly its share and makes room; its 16-GPU job x is spared.
func TestReclaimTakesBackOnlyWhatIsBorrowed(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	teamJob(t, s, "x", "team-b", 0, map[string]int64{"n1": 8, "n2": 8})
	teamJob(t, s, "y", "team-b", 0, map[string]int64{"n3": 8})
	g, jobs := teamGang("a", "team-a", 2, 8, 0)
	d := NewScheduler().Schedule(s, g.Tasks, jobs)
	if got := evictedJobs(d); !slices.Equal(got, []string{"y"}) {
		t.Errorf("evicted %v, want only y", got)
	}
	if r := d.Pending["a-0"]; !strings.Contains(r, "Reclaiming GPUs borrowed by team-b") {
		t.Errorf("reason = %q", r)
	}
	if d := (&Scheduler{NoReclaim: true}).Schedule(s, g.Tasks, jobs); len(d.Evictions) != 0 {
		t.Errorf("NoReclaim evicted %v", d.Evictions)
	}
}

// A team owed fewer GPUs than its gang needs may not reclaim: team-a already runs 8
// of its 16, so it is owed 8 and cannot evict others to start a 16-GPU gang. (With
// two teams, what one is owed is what the other borrows, so "never push a team
// below its share" would refuse here too; this pins the combined behavior.)
func TestReclaimOnlyUpToWhatTheTeamIsOwed(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	teamJob(t, s, "mine", "team-a", 0, map[string]int64{"n1": 8})
	teamJob(t, s, "x", "team-b", 0, map[string]int64{"n2": 8, "n3": 8})
	g, jobs := teamGang("a", "team-a", 2, 8, 0)
	if d := NewScheduler().Schedule(s, g.Tasks, jobs); len(d.Evictions) != 0 {
		t.Errorf("evicted %v; team-a is owed 8, less than the 16 it asks for", evictedJobs(d))
	}
}

// Reclaim never evicts more urgent work: team-b's borrowed GPUs run a priority-100
// job, and team-a's waiting gang is priority 0.
func TestReclaimNeverEvictsHigherPriorityWork(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	teamJob(t, s, "x", "team-b", 100, map[string]int64{"n1": 8, "n2": 8})
	teamJob(t, s, "y", "team-b", 100, map[string]int64{"n3": 8})
	g, jobs := teamGang("a", "team-a", 2, 8, 0)
	if d := NewScheduler().Schedule(s, g.Tasks, jobs); len(d.Evictions) != 0 {
		t.Errorf("evicted %v; reclaim must not evict higher-priority jobs", evictedJobs(d))
	}
}

// keepsShares refuses a reclaim that would push the borrowing team below its own
// share: team-b uses 24 of a 16 share, so losing 16 would leave it at 8.
func TestReclaimNeverPushesATeamBelowItsShare(t *testing.T) {
	shares := map[string]TeamShare{"team-b": {Team: "team-b", Deserved: 16, Used: 24}}
	g, _ := teamGang("a", "team-a", 2, 8, 0)
	eight := &RunningJob{ID: "y", Queue: "team-b", Tasks: []*Task{{Request: Resources{GPU: 8}}}}
	sixteen := &RunningJob{ID: "x", Queue: "team-b", Tasks: []*Task{{Request: Resources{GPU: 8}}, {Request: Resources{GPU: 8}}}}
	if !keepsShares([]*RunningJob{eight}, g, shares) {
		t.Error("evicting 8 of team-b's 24 (share 16) should be allowed")
	}
	if keepsShares([]*RunningJob{sixteen}, g, shares) {
		t.Error("evicting 16 of team-b's 24 (share 16) must be refused")
	}
}

// The urgent story, one cycle after the eviction on a real cluster: batch-a's pods
// are still shutting down. The urgent gang must wait for them, not evict batch-b too.
func TestWaitsForEvictedPodsInsteadOfEvictingMore(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	runJob(t, s, "batch-a", 0, 0, map[string]int64{"n1": 8, "n2": 8})
	runJob(t, s, "batch-b", 0, 1, map[string]int64{"n3": 8, "n4": 8})
	for _, n := range []string{"n1", "n2"} {
		for _, tk := range s.Node(n).Tasks() {
			tk.Leaving = true // evicted last cycle, still terminating
		}
	}
	g, jobs := teamGang("urgent", "", 2, 8, 100)
	d := NewScheduler().Schedule(s, g.Tasks, jobs)
	if len(d.Evictions) != 0 || len(d.Bindings) != 0 {
		t.Errorf("evictions %v, bindings %v; want neither while batch-a is still leaving", d.Evictions, d.Bindings)
	}
	if r := d.Pending["urgent-0"]; !strings.Contains(r, "Waiting for evicted pods to finish shutting down") {
		t.Errorf("reason = %q", r)
	}
}
