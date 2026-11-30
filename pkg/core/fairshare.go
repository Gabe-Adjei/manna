package core

// Fair share between teams: how many GPUs each team deserves this cycle, and how
// many it is using. The scheduler uses this to let teams that are owed GPUs go
// first, so one team flooding the queue cannot lock the others out.

import (
	"maps"
	"slices"
)

// TeamShare is one team's slice of the cluster in one scheduling cycle.
type TeamShare struct {
	Team string `json:"team"`
	// Deserved is how many GPUs the team is entitled to right now.
	Deserved int64 `json:"deserved"`
	// Used is how many GPUs the team's running pods hold.
	Used int64 `json:"used"`
}

// Owed is how many GPUs the team is short of its share; negative when it is
// borrowing more than its share.
func (t TeamShare) Owed() int64 { return t.Deserved - t.Used }

// TeamShares works out every active team's share. A team is active if it has pods
// holding GPUs or gangs waiting for GPUs; inactive teams do not need a slice, so
// active teams may borrow theirs. Teams that use no GPUs (on a real cluster:
// kube-system, the scheduler's own namespace, and the like) never take a slice.
// Teams listed in fixed are entitled to that many GPUs; every other active team
// gets an equal part of what is left. With fixed empty, active teams simply split
// the cluster equally, so nothing needs configuring.
func TeamShares(s *Snapshot, waiting []*Gang, fixed map[string]int64) map[string]TeamShare {
	shares := map[string]TeamShare{}
	touch := func(team string) TeamShare {
		if _, ok := shares[team]; !ok {
			shares[team] = TeamShare{Team: team}
		}
		return shares[team]
	}
	for _, n := range s.Nodes {
		for _, t := range n.Tasks() {
			if t.Request.GPU == 0 {
				continue
			}
			sh := touch(t.Queue)
			sh.Used += t.Request.GPU
			shares[t.Queue] = sh
		}
	}
	for _, g := range waiting {
		if g.GPUs() > 0 {
			touch(g.Job.Queue)
		}
	}

	remaining := s.TotalCapacity().GPU
	var equal []string
	for _, team := range slices.Sorted(maps.Keys(shares)) {
		if gpus, ok := fixed[team]; ok {
			sh := shares[team]
			sh.Deserved = gpus
			shares[team] = sh
			remaining -= gpus
		} else {
			equal = append(equal, team)
		}
	}
	if remaining < 0 {
		remaining = 0
	}
	for i, team := range equal {
		sh := shares[team]
		// Split evenly; the first teams in name order get the leftover GPUs, one each.
		sh.Deserved = remaining / int64(len(equal))
		if int64(i) < remaining%int64(len(equal)) {
			sh.Deserved++
		}
		shares[team] = sh
	}
	return shares
}
