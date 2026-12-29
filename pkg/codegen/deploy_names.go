package codegen

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func deploymentKeySize(module string) int {
	size := 0
	for _, r := range module {
		size += utf8.RuneLen(unicode.ToUpper(r))
	}
	return size
}

// Aliases contain only names that differ in the deployment target.
type deploymentAliases map[string]string

func (aliases deploymentAliases) name(module string) string {
	if aliases != nil {
		if alias := aliases[module]; alias != "" {
			return alias
		}
	}
	return module
}

func planDeploymentAliases(modules []moduleInfo, suffix string, system ...string) deploymentAliases {
	return planTargetAliases(modules, suffix, system, false)
}

// Compose derives image names from services. Docker stages must also agree
// with the normalized names that Compose uses as build targets.
func planComposeAliases(modules []moduleInfo, suffix string, system ...string) deploymentAliases {
	return planTargetAliases(modules, suffix, system, true)
}

func planTargetAliases(modules []moduleInfo, suffix string, system []string, lowercase bool) deploymentAliases {
	if !deploymentNamesMayCollide(modules, suffix, system, lowercase) {
		return nil
	}
	claimed := make(map[string]bool, len(system)+len(modules))
	natural := make(map[string]bool, len(system)+len(modules))
	for _, name := range system {
		claimed[name] = true
		natural[name] = true
	}
	for _, module := range modules {
		reserveDeploymentName(natural, strings.ToLower(module.name), suffix)
	}

	var aliases deploymentAliases
	for _, module := range modules {
		name := strings.ToLower(module.name)
		if lowercase {
			name = dockerModuleName(name)
		}
		collision := deploymentNameTaken(claimed, name, suffix)
		if collision {
			name = availableDeploymentAlias(name, suffix, claimed, natural)
		}
		if collision || lowercase && name != module.name {
			if aliases == nil {
				aliases = make(deploymentAliases)
			}
			aliases[module.name] = name
		}
		reserveDeploymentName(claimed, name, suffix)
	}
	return aliases
}

// Docker repository components admit one or two interior underscores.
// Derive aliases from the spelling alone so adding a sibling cannot change
// which repository a deployment pulls from. Preserve valid existing images.
func needsImageAlias(name string) bool {
	return len(name) > 0 && name[0] >= '0' && name[0] <= '9' || strings.HasPrefix(name, "_") || strings.HasSuffix(name, "_") || strings.Contains(name, "___")
}

func dockerModuleName(lower string) string {
	if !needsImageAlias(lower) {
		return lower
	}
	return normalizedDeploymentLabel(lower, true)
}

// Keep the readable prefix and derive the suffix from the full input,
// including any part that is truncated or collapsed during normalization.
func normalizedDeploymentLabel(raw string, withDigest bool) string {
	name := normalizeHelmLabel(raw)
	if name == "" {
		name = "module"
	} else if withDigest && name[0] >= '0' && name[0] <= '9' {
		// The image component is also a Dockerfile stage, which must start with a letter.
		name = "module-" + name
	}
	if !withDigest && len(name) <= helmLabelLimit {
		return name
	}
	digest := sha256.Sum256([]byte(raw))
	return fmt.Sprintf("%s-%x", strings.TrimRight(name[:min(len(name), helmLabelLimit-17)], "-"), digest[:8])
}

func deploymentNamesMayCollide(modules []moduleInfo, suffix string, system []string, lowercase bool) bool {
	for _, module := range modules {
		name := strings.ToLower(module.name)
		if name != module.name || lowercase && needsImageAlias(name) || suffix != "" && strings.HasSuffix(name, suffix) {
			return true
		}
		for _, reserved := range system {
			if name == reserved || suffix != "" && strings.HasSuffix(reserved, suffix) && name == strings.TrimSuffix(reserved, suffix) {
				return true
			}
		}
	}
	return false
}

func reserveDeploymentName(set map[string]bool, name, suffix string) {
	set[name] = true
	if suffix != "" {
		set[name+suffix] = true
	}
}

func deploymentNameTaken(set map[string]bool, name, suffix string) bool {
	return set[name] || suffix != "" && set[name+suffix]
}

func availableDeploymentAlias(name, suffix string, claimed, natural map[string]bool) string {
	base := "module-" + name
	candidate := base
	for index := 2; deploymentNameTaken(claimed, candidate, suffix) || deploymentNameTaken(natural, candidate, suffix); index++ {
		candidate = base + "-" + strconv.Itoa(index)
	}
	return candidate
}
