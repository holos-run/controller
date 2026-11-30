package substrate

import (
	"slices"

	substratev1alpha1 "go.holos.run/controller/api/substrate/v1alpha1"
	ateapi "go.holos.run/controller/internal/substrate/ateapi/v1"
)

// Access policy roles the spec names.
const (
	roleOwner  = "owner"
	roleEditor = "editor"
)

// desiredBindings are the spec's members by role, owner first. A role with no
// member is left out.
func desiredBindings(spec substratev1alpha1.AtespaceSpec) []substratev1alpha1.AtespaceBinding {
	var out []substratev1alpha1.AtespaceBinding
	if len(spec.Owners) > 0 {
		out = append(out, substratev1alpha1.AtespaceBinding{Role: roleOwner, Members: slices.Clone(spec.Owners)})
	}
	if len(spec.Editors) > 0 {
		out = append(out, substratev1alpha1.AtespaceBinding{Role: roleEditor, Members: slices.Clone(spec.Editors)})
	}
	return out
}

// toAPIBindings is a new policy's bindings: the desired ones as they are.
func toAPIBindings(desired []substratev1alpha1.AtespaceBinding) []*ateapi.Binding {
	out := make([]*ateapi.Binding, 0, len(desired))
	for _, b := range desired {
		out = append(out, &ateapi.Binding{Role: b.Role, Members: principalStrings(b.Members)})
	}
	return out
}

// mergeBindings heals an existing policy's bindings toward the desired ones.
// It returns the new bindings, whether anything changed, and the members the
// controller now manages. A member the controller manages (managed) that is no
// longer desired is removed from its role; a desired member missing from its
// role is added, to the role's first binding or to a new binding at the end.
// Every other member stays, so whatever an owner added through Substrate's API
// is left as it is. A binding left with no member is dropped, since the API
// refuses one.
//
// The controller manages a member only if it added it, now or before: a
// member already in the policy when the spec first names it, such as one an
// owner added through the API, stays the owner's, and is left in place when
// the spec drops it again.
func mergeBindings(current []*ateapi.Binding, desired, managed []substratev1alpha1.AtespaceBinding) ([]*ateapi.Binding, bool, []substratev1alpha1.AtespaceBinding) {
	want := byRole(desired)
	had := byRole(managed)
	changed := false

	out := make([]*ateapi.Binding, 0, len(current)+len(desired))
	for _, b := range current {
		members := make([]string, 0, len(b.GetMembers()))
		for _, m := range b.GetMembers() {
			if slices.Contains(had[b.GetRole()], m) && !slices.Contains(want[b.GetRole()], m) {
				changed = true
				continue
			}
			members = append(members, m)
		}
		if len(members) == 0 && len(b.GetMembers()) > 0 {
			continue
		}
		out = append(out, &ateapi.Binding{Role: b.GetRole(), Members: members})
	}

	var next []substratev1alpha1.AtespaceBinding
	for _, d := range desired {
		var mine []substratev1alpha1.Principal
		for _, m := range d.Members {
			member := string(m)
			if hasMember(out, d.Role, member) {
				// Already bound: the controller's only if it bound it before.
				if slices.Contains(had[d.Role], member) {
					mine = append(mine, m)
				}
				continue
			}
			changed = true
			mine = append(mine, m)
			if i := slices.IndexFunc(out, func(b *ateapi.Binding) bool { return b.GetRole() == d.Role }); i >= 0 {
				out[i].Members = append(out[i].Members, member)
				continue
			}
			out = append(out, &ateapi.Binding{Role: d.Role, Members: []string{member}})
		}
		if len(mine) > 0 {
			next = append(next, substratev1alpha1.AtespaceBinding{Role: d.Role, Members: mine})
		}
	}
	return out, changed, next
}

func byRole(bindings []substratev1alpha1.AtespaceBinding) map[string][]string {
	out := make(map[string][]string, len(bindings))
	for _, b := range bindings {
		out[b.Role] = append(out[b.Role], principalStrings(b.Members)...)
	}
	return out
}

func hasMember(bindings []*ateapi.Binding, role, member string) bool {
	for _, b := range bindings {
		if b.GetRole() == role && slices.Contains(b.GetMembers(), member) {
			return true
		}
	}
	return false
}

func principalStrings(ps []substratev1alpha1.Principal) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = string(p)
	}
	return out
}
