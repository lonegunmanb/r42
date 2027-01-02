package diverge

import (
	"fmt"
	"sort"

	"github.com/lonegunmanb/r42/internal/plan"
)

// ComputeDivergeSubgraph partitions a plan into the targeted downstream rerun
// closure and the remaining cloned subgraph.
func ComputeDivergeSubgraph(planned *plan.Plan, targetAddrs []string) (rerunAddrs, clonedAddrs []string, err error) {
	if planned == nil {
		return nil, nil, fmt.Errorf("planned plan is required")
	}
	uniqueTargets := make([]string, 0, len(targetAddrs))
	seen := make(map[string]struct{}, len(targetAddrs))
	for _, address := range targetAddrs {
		if _, exists := seen[address]; exists {
			continue
		}
		seen[address] = struct{}{}
		uniqueTargets = append(uniqueTargets, address)
	}
	if len(uniqueTargets) == 0 {
		return nil, nil, fmt.Errorf("at least one diverge target address is required")
	}
	nodes := planned.Nodes()
	nodeByAddress := make(map[string]plan.NodeSpec, len(nodes))
	for _, node := range nodes {
		nodeByAddress[node.Address] = node
	}
	for _, address := range uniqueTargets {
		if _, scopeErr := rootStaticResearchName(address); scopeErr != nil {
			return nil, nil, scopeErr
		}
		if _, exists := nodeByAddress[address]; !exists {
			return nil, nil, fmt.Errorf("diverge target %q was not found in the planned plan", address)
		}
	}

	rerunSet := make(map[string]struct{}, len(uniqueTargets))
	for _, address := range uniqueTargets {
		rerunSet[address] = struct{}{}
	}
	for {
		changed := false
		for _, node := range nodes {
			if _, exists := rerunSet[node.Address]; exists {
				continue
			}
			for _, dependency := range node.Dependencies {
				if _, rerun := rerunSet[dependency]; rerun {
					rerunSet[node.Address] = struct{}{}
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}

	indegree := make(map[string]int, len(rerunSet))
	dependents := make(map[string][]string, len(rerunSet))
	for address := range rerunSet {
		indegree[address] = 0
	}
	for address := range rerunSet {
		node := nodeByAddress[address]
		for _, dependency := range node.Dependencies {
			if _, inside := rerunSet[dependency]; !inside {
				continue
			}
			indegree[address]++
			dependents[dependency] = append(dependents[dependency], address)
		}
	}
	zero := make([]string, 0)
	for address, degree := range indegree {
		if degree == 0 {
			zero = append(zero, address)
		}
	}
	sort.Strings(zero)
	rerunAddrs = make([]string, 0, len(rerunSet))
	for len(zero) > 0 {
		next := zero[0]
		zero = zero[1:]
		rerunAddrs = append(rerunAddrs, next)
		for _, dependent := range dependents[next] {
			indegree[dependent]--
			if indegree[dependent] == 0 {
				zero = append(zero, dependent)
			}
		}
		sort.Strings(zero)
	}
	if len(rerunAddrs) != len(rerunSet) {
		return nil, nil, fmt.Errorf("diverge rerun subgraph contains a dependency cycle")
	}

	clonedAddrs = make([]string, 0, len(nodes)-len(rerunSet))
	for _, node := range nodes {
		if _, rerun := rerunSet[node.Address]; !rerun {
			clonedAddrs = append(clonedAddrs, node.Address)
		}
	}
	sort.Strings(clonedAddrs)
	return rerunAddrs, clonedAddrs, nil
}
