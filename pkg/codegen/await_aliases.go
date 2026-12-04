package codegen

type awaitAliasPair struct {
	left, right string
}

type awaitPointerHistory struct {
	readers, writers []string
}

// Use a single Go pointer comparison only when it accounts for every possible
// conflict in the layer. Include nonadjacent accesses, because a gate between
// unrelated intervening tasks can currently order a later access transitively.
func awaitStableAliasPair(effects []awaitTaskEffects) awaitAliasPair {
	written := make(map[awaitRegion]bool)
	rebound := make(map[string]bool)
	model := ""
	for _, task := range effects {
		for _, access := range task.accesses {
			if access.region.object {
				// Different top-level pointers only separate the bytes of
				// those objects. An indirect scalar or nested object may
				// still point into one of them, even under another DSL type.
				if access.root == "" {
					return awaitAliasPair{}
				}
				if !access.inline {
					if model != "" && model != access.region.name {
						return awaitAliasPair{}
					}
					model = access.region.name
				}
			}
			if access.write {
				written[access.region] = true
			}
			if access.rebound {
				rebound[access.region.name] = true
			}
		}
	}

	var pair awaitAliasPair
	history := make(map[awaitRegion]awaitPointerHistory)
	for _, task := range effects {
		for _, access := range task.accesses {
			if !written[access.region] {
				continue
			}
			prior := history[access.region]
			if !pair.addConflicts(access, prior.writers, rebound) {
				return awaitAliasPair{}
			}
			if access.write {
				if !pair.addConflicts(access, prior.readers, rebound) {
					return awaitAliasPair{}
				}
				prior.writers = append(prior.writers, access.root)
			} else {
				prior.readers = append(prior.readers, access.root)
			}
			history[access.region] = prior
		}
	}
	return pair
}

func (pair *awaitAliasPair) addConflicts(access awaitAccess, roots []string, rebound map[string]bool) bool {
	for _, earlier := range roots {
		if !access.region.object || earlier == "" || access.root == "" ||
			earlier == access.root || rebound[earlier] || rebound[access.root] {
			return false
		}
		current := awaitAliasPair{min(earlier, access.root), max(earlier, access.root)}
		if pair.left != "" && *pair != current {
			return false
		}
		*pair = current
	}
	return true
}
