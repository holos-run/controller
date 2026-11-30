package substrate

import (
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"

	substratev1alpha1 "go.holos.run/controller/api/substrate/v1alpha1"
	ateapi "go.holos.run/controller/internal/substrate/ateapi/v1"
)

const (
	owner   = "user:system:serviceaccount:example:ate-client"
	machine = "user:system:serviceaccount:machines-api:machines-api"
	added   = "user:someone@example.com"
)

func binding(role string, members ...substratev1alpha1.Principal) substratev1alpha1.AtespaceBinding {
	return substratev1alpha1.AtespaceBinding{Role: role, Members: members}
}

func TestMergeBindings(t *testing.T) {
	cases := []struct {
		name    string
		current []*ateapi.Binding
		desired []substratev1alpha1.AtespaceBinding
		managed []substratev1alpha1.AtespaceBinding
		want    []*ateapi.Binding
		changed bool
		// next is the managed set mergeBindings returns.
		next []substratev1alpha1.AtespaceBinding
	}{
		{
			name:    "agrees",
			current: []*ateapi.Binding{{Role: "owner", Members: []string{owner}}},
			desired: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			managed: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			want:    []*ateapi.Binding{{Role: "owner", Members: []string{owner}}},
			next:    []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
		},
		{
			name:    "a member already bound when the spec first names it is not the controller's",
			current: []*ateapi.Binding{{Role: "owner", Members: []string{owner, added}}},
			desired: []substratev1alpha1.AtespaceBinding{binding("owner", owner, added)},
			managed: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			want:    []*ateapi.Binding{{Role: "owner", Members: []string{owner, added}}},
			next:    []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
		},
		{
			name:    "so dropping it from the spec leaves it",
			current: []*ateapi.Binding{{Role: "owner", Members: []string{owner, added}}},
			desired: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			managed: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			want:    []*ateapi.Binding{{Role: "owner", Members: []string{owner, added}}},
			next:    []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
		},
		{
			name:    "an owner added through the API stays",
			current: []*ateapi.Binding{{Role: "owner", Members: []string{owner, added}}, {Role: "viewer", Members: []string{added}}},
			desired: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			managed: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			want:    []*ateapi.Binding{{Role: "owner", Members: []string{owner, added}}, {Role: "viewer", Members: []string{added}}},
			next:    []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
		},
		{
			name:    "a missing owner is put back",
			current: []*ateapi.Binding{{Role: "owner", Members: []string{added}}},
			desired: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			want:    []*ateapi.Binding{{Role: "owner", Members: []string{added, owner}}},
			changed: true,
			next:    []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
		},
		{
			name:    "a new editor gets a binding",
			current: []*ateapi.Binding{{Role: "owner", Members: []string{owner}}},
			desired: []substratev1alpha1.AtespaceBinding{binding("owner", owner), binding("editor", machine)},
			want:    []*ateapi.Binding{{Role: "owner", Members: []string{owner}}, {Role: "editor", Members: []string{machine}}},
			changed: true,
			next:    []substratev1alpha1.AtespaceBinding{binding("editor", machine)},
		},
		{
			name:    "an editor the controller bound and the spec dropped is removed",
			current: []*ateapi.Binding{{Role: "owner", Members: []string{owner}}, {Role: "editor", Members: []string{machine}}},
			desired: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			managed: []substratev1alpha1.AtespaceBinding{binding("owner", owner), binding("editor", machine)},
			want:    []*ateapi.Binding{{Role: "owner", Members: []string{owner}}},
			changed: true,
			next:    []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
		},
		{
			name:    "an editor the controller never bound stays",
			current: []*ateapi.Binding{{Role: "owner", Members: []string{owner}}, {Role: "editor", Members: []string{machine}}},
			desired: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			managed: []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
			want:    []*ateapi.Binding{{Role: "owner", Members: []string{owner}}, {Role: "editor", Members: []string{machine}}},
			next:    []substratev1alpha1.AtespaceBinding{binding("owner", owner)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed, next := mergeBindings(tc.current, tc.desired, tc.managed)
			if !reflect.DeepEqual(next, tc.next) {
				t.Errorf("managed = %v, want %v", next, tc.next)
			}
			if changed != tc.changed {
				t.Errorf("changed = %v, want %v", changed, tc.changed)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("bindings = %v, want %v", got, tc.want)
			}
			for i := range got {
				if !proto.Equal(got[i], tc.want[i]) {
					t.Errorf("binding %d = %v, want %v", i, got[i], tc.want[i])
				}
			}
		})
	}
}
