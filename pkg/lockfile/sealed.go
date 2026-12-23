package lockfile

import (
	"fmt"
	"strings"
)

// A sealed field is a tag, not a payload field. The payload has its own
// numbering space, including for variants that currently carry no values.
func (lf *LockFile) validateSealed(group, name string, o *ModelLock) error {
	if group != "types" && o.Kind != "" {
		return fmt.Errorf("luxo.lock unexpected %s kind %q", group, o.Kind)
	}
	switch o.Kind {
	case "":
		if strings.Contains(name, ".") && o.Service != "" {
			return fmt.Errorf("luxo.lock invalid ordinary type name %s", name)
		}
	case "sealed":
		for variant, f := range o.Fields {
			payload := lf.Types[name+"."+variant]
			if payload == nil || payload.Kind != "sealedVariant" || payload.Service != o.Service || f.Type != name+"."+variant {
				return fmt.Errorf("luxo.lock invalid sealed variant %s.%s", name, variant)
			}
		}
	case "sealedVariant":
		owner, variant, found := strings.Cut(name, ".")
		parent := lf.Types[owner]
		if !found || owner == "" || variant == "" || strings.Contains(variant, ".") || parent == nil || parent.Kind != "sealed" || parent.Fields[variant].Type != name {
			return fmt.Errorf("luxo.lock sealed payload %q has no sealed owner", name)
		}
	default:
		return fmt.Errorf("luxo.lock unknown type kind %q in %s", o.Kind, name)
	}
	return nil
}
