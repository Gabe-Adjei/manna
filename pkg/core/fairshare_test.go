package core

// Tests for working out each team's fair share of the cluster.

import (
	"testing"
)

// teamTask is a running pod of the given team.
func teamTask(t *testing.T, s *Snapshot, id, team, node string, gpus int64) {
	t.Helper()
	tk := task(id, gpus)
	tk.Queue = team
	if err := s.Assign(tk, node); err != nil {
		t.Fatal(err)
	}
}

// waitingGang is a one-pod gang of the given team, waiting to be placed.
func waitingGang(id, team string) *Gang {
	j := &Job{ID: id, Queue: team, MinMember: 1}
	tk := &Task{ID: id, Job: id, Queue: team, Request: Resources{GPU: 8}}
	j.Tasks = []*Task{tk}
	return &Gang{Job: j, Tasks: j.Tasks}
}

func TestTeamShares(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *Snapshot) []*Gang
		fixed map[string]int64
		want  map[string]TeamShare
	}{
		{
			// The noisy-neighbor story at tick 5: team-b holds the whole cluster,
			// team-a has a job waiting. Each deserves half, so team-a is owed 16.
			name: "two active teams split equally",
			setup: func(t *testing.T, s *Snapshot) []*Gang {
				for i := 1; i <= 4; i++ {
					teamTask(t, s, "b"+string(rune('0'+i)), "team-b", nodeName(i), 8)
				}
				return []*Gang{waitingGang("dev", "team-a")}
			},
			want: map[string]TeamShare{
				"team-a": {Team: "team-a", Deserved: 16, Used: 0},
				"team-b": {Team: "team-b", Deserved: 16, Used: 32},
			},
		},
		{
			name: "a team alone deserves the whole cluster",
			setup: func(t *testing.T, s *Snapshot) []*Gang {
				teamTask(t, s, "b1", "team-b", "n1", 8)
				return nil
			},
			want: map[string]TeamShare{"team-b": {Team: "team-b", Deserved: 32, Used: 8}},
		},
		{
			name: "a fixed share, and the rest split among the others",
			setup: func(t *testing.T, s *Snapshot) []*Gang {
				return []*Gang{waitingGang("a", "team-a"), waitingGang("b", "team-b"), waitingGang("c", "team-c")}
			},
			fixed: map[string]int64{"team-a": 20},
			want: map[string]TeamShare{
				"team-a": {Team: "team-a", Deserved: 20},
				"team-b": {Team: "team-b", Deserved: 6},
				"team-c": {Team: "team-c", Deserved: 6},
			},
		},
		{
			name: "an uneven split gives leftover GPUs to the first teams by name",
			setup: func(t *testing.T, s *Snapshot) []*Gang {
				return []*Gang{waitingGang("a", "team-a"), waitingGang("b", "team-b"), waitingGang("c", "team-c")}
			},
			want: map[string]TeamShare{
				"team-a": {Team: "team-a", Deserved: 11},
				"team-b": {Team: "team-b", Deserved: 11},
				"team-c": {Team: "team-c", Deserved: 10},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSnapshot(fourNodes())
			got := TeamShares(s, tc.setup(t, s), tc.fixed)
			if len(got) != len(tc.want) {
				t.Fatalf("teams = %v, want %v", got, tc.want)
			}
			for team, w := range tc.want {
				if got[team] != w {
					t.Errorf("%s = %+v, want %+v", team, got[team], w)
				}
			}
		})
	}
}

func TestOwed(t *testing.T) {
	if o := (TeamShare{Deserved: 16, Used: 0}).Owed(); o != 16 {
		t.Errorf("owed = %d, want 16", o)
	}
	if o := (TeamShare{Deserved: 16, Used: 32}).Owed(); o != -16 {
		t.Errorf("owed = %d, want -16 (borrowing 16)", o)
	}
}

func nodeName(i int) string { return "n" + string(rune('0'+i)) }

// Story: team-b's older big gang cannot fit, and a newer small gang starts ahead of
// it. When the small gang is team-a's and team-a is owed more GPUs, fair share let
// it go first, so team-b's gang is not counted as overtaken. When it is team-b's
// own newer gang, it is.
func TestTallyIgnoresOvertakesFairShareCaused(t *testing.T) {
	setup := func(t *testing.T) *Snapshot {
		s := NewSnapshot(fourNodes())
		for i := 1; i <= 3; i++ {
			teamTask(t, s, "b-run"+nodeName(i), "team-b", nodeName(i), 8) // team-b holds 24, team-a 0
		}
		return s
	}
	var seq int64
	big, bigT := gang("big", 2, 8, 0, 0, &seq) // needs 16; only 8 free, so it waits
	big.Queue = "team-b"
	for _, tk := range bigT {
		tk.Queue = "team-b"
	}
	for _, tc := range []struct {
		team string
		want int64
	}{
		{"team-a", 0}, // owed 16 vs team-b borrowing 8: a fair overtake
		{"team-b", 8}, // same team: counts
	} {
		t.Run(tc.team, func(t *testing.T) {
			sc := NewScheduler()
			small, smallT := gang("small", 1, 8, 0, 1, &seq)
			small.Queue = tc.team
			smallT[0].Queue = tc.team
			d := sc.Schedule(setup(t), append(bigT, smallT...), map[string]*Job{"big": big, "small": small})
			if len(d.Bindings) != 1 || d.Bindings[0].TaskID != smallT[0].ID {
				t.Fatalf("bindings = %v, want only the small gang placed", d.Bindings)
			}
			if got := sc.skipped["big"]; got != tc.want {
				t.Errorf("big's tally = %d, want %d", got, tc.want)
			}
		})
	}
}

// Story: team-b's big 2x8 gang is protected, and r2 (n3, n4) is held for it. Team-a
// is owed GPUs, so fair share tries its small gang first. The hold is decided
// before anyone is placed, so the small gang must not take n4's free GPUs (it used
// to, because the hold was only set on reaching the protected gang).
func TestHoldAppliesToGangsTriedBeforeTheProtectedOne(t *testing.T) {
	s := NewSnapshot(rackedNodes())
	teamTask(t, s, "b1", "team-b", "n1", 8)
	teamTask(t, s, "b2", "team-b", "n2", 8)
	teamTask(t, s, "b4", "team-b", "n4", 2)
	var seq int64
	big, bigT := gang("big", 2, 8, 0, 0, &seq)
	big.Queue = "team-b"
	for _, tk := range bigT {
		tk.Queue = "team-b"
	}
	small, smallT := gang("small", 1, 4, 0, 1, &seq)
	small.Queue, smallT[0].Queue = "team-a", "team-a"

	sc := &Scheduler{skipped: map[string]int64{"big": 16}} // big has been overtaken
	d := sc.Schedule(s, append(bigT, smallT...), map[string]*Job{"big": big, "small": small})
	if len(d.Bindings) != 0 {
		t.Errorf("bindings = %v; want nothing started on the machines held for big", d.Bindings)
	}
	if d.Held["n3"] != "big" || d.Held["n4"] != "big" {
		t.Errorf("held = %v, want n3 and n4 held for big", d.Held)
	}
}

// Found on the real cluster: kube-system and other namespaces run pods that use no
// GPUs. They must not count as teams, or the GPUs get split five ways and a team that
// is owed half the cluster looks owed a fifth (and could not reclaim).
func TestTeamsUsingNoGPUsGetNoShare(t *testing.T) {
	s := NewSnapshot(fourNodes())
	for i := 1; i <= 4; i++ {
		teamTask(t, s, "b"+nodeName(i), "team-b", nodeName(i), 8)
	}
	sys := task("coredns", 0) // a CPU-only system pod
	sys.Queue = "kube-system"
	if err := s.Record(sys, "n1"); err != nil {
		t.Fatal(err)
	}
	got := TeamShares(s, []*Gang{waitingGang("dev", "team-a")}, nil)
	if _, ok := got["kube-system"]; ok || got["team-a"].Deserved != 16 || got["team-b"].Deserved != 16 {
		t.Errorf("shares = %+v; want team-a and team-b at 16 each, kube-system not a team", got)
	}
}
