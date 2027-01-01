package domain

import (
	"fmt"
	"sort"
)

// PlanDivergeClone computes the non-rerun upstream artifact pins and the
// transitive rerun subgraph for a diverge clone without performing I/O.
func PlanDivergeClone(state RunState, overrideTargets []string) (DivergeClonePlan, error) {
	for _, addr := range overrideTargets {
		if _, exists := state.Nodes[addr]; !exists {
			return DivergeClonePlan{}, ErrInvalidNode
		}
	}
	plan := DivergeClonePlan{
		SourceRunID:             state.RunID,
		OverrideTargets:         append([]string(nil), overrideTargets...),
		PinnedUpstreamArtifacts: map[string]DivergeArtifactRef{},
	}
	if len(overrideTargets) > 0 {
		plan.RerunNodes = descendants(state, overrideTargets)
		plan.RerunSubgraph = append([]string(nil), plan.RerunNodes...)
	}
	rerun := make(map[string]bool, len(plan.RerunNodes))
	for _, addr := range plan.RerunNodes {
		rerun[addr] = true
	}
	addrs := make([]string, 0, len(state.Nodes))
	for addr := range state.Nodes {
		addrs = append(addrs, addr)
	}
	sort.Strings(addrs)
	for _, addr := range addrs {
		if rerun[addr] {
			continue
		}
		rec := state.Nodes[addr]
		if rec.Status != NodeStatusSucceeded {
			continue
		}
		plan.PinnedUpstreamArtifacts[addr] = DivergeArtifactRef{
			Addr:        addr,
			ArtifactRef: fmt.Sprintf("%s/%s/%d/%d", state.RunID, rec.Addr, rec.Gen, rec.Attempt),
			Gen:         rec.Gen,
			Attempt:     rec.Attempt,
		}
	}
	return plan, nil
}

// PlanDivergeClone computes a diverge clone plan from the run state receiver.
func (in RunState) PlanDivergeClone(overrideTargets []string) (DivergeClonePlan, error) {
	return PlanDivergeClone(in, overrideTargets)
}
