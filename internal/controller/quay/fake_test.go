package quay

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"go.holos.run/controller/internal/quay"
)

// fakeOrgClient is a recording, in-memory stand-in for the Quay organization API
// the reconciler drives. It satisfies OrgClient so a test injects it via the
// reconciler's ClientFactory, exercising the full reconcile loop without HTTP or a
// live Quay. It records every call so tests can assert create-vs-adopt behavior
// and idempotent delete.
type fakeOrgClient struct {
	mu sync.Mutex

	// existing is the set of org names that already exist in the fake Quay.
	// GetOrganization returns a 404 APIError for any name not in this set.
	existing map[string]bool

	// emails records each org's current contact email, so UpdateOrganization
	// drift is observable and GetOrganization reads it back.
	emails map[string]string

	// markers records each org's ownership-marker robot description (the
	// holos-owner robot). A name absent from this map has no marker; GetOrganization
	// Robot then returns 404.
	markers map[string]string

	// teams records each org's teams keyed by "<org>/<team>", modeling the org
	// payload's teams map the reconciler reconciles spec.syncedTeams against.
	teams map[string]quay.Team
	// teamSync records each team's bound OIDC group keyed by "<org>/<team>"; a key
	// absent from this map means the team is not synced. It backs GetTeamMembers'
	// sync binding and the EnableTeamSync/DisableTeamSync transitions.
	teamSync map[string]string
	// prototypes records each org's default-permission prototypes keyed by org
	// name, modeling the org prototypes collection. IDs are assigned on create.
	prototypes map[string][]quay.Prototype
	// nextPrototypeID is the monotonically-increasing source of synthetic prototype
	// IDs CreatePrototype assigns.
	nextPrototypeID int

	// listTeamsErr/upsertTeamErr/enableSyncErr/listPrototypesErr/createPrototypeErr,
	// when non-nil, are returned by the corresponding method to simulate a Quay
	// failure on a team/prototype operation.
	listTeamsErr       error
	upsertTeamErr      error
	enableSyncErr      error
	deleteTeamErr      error
	listPrototypesErr  error
	createPrototypeErr error

	// getErr, when non-nil, is returned by GetOrganization regardless of the
	// org's existence — used to simulate a non-404 Quay error (auth/server).
	getErr error
	// createErr, when non-nil, is returned by CreateOrganization — used to
	// simulate a Quay create failure.
	createErr error
	// updateErr, when non-nil, is returned by UpdateOrganization.
	updateErr error
	// createRaceExisting, when non-empty, names an org that "appears" the moment
	// CreateOrganization is called even though GetOrganization 404'd — used to
	// simulate the create race where a duplicate (409 conflict) is returned.
	createRaceExisting string
	// deleteErr, when non-nil, is returned by DeleteOrganizationIfExists.
	deleteErr error
	// robotCreateErr, when non-nil, is returned by CreateOrganizationRobot — used
	// to simulate a failed marker stamp.
	robotCreateErr error
	// robotCreateErrs, when non-empty, is consumed by CreateOrganizationRobot
	// before robotCreateErr so tests can fail one marker write and let a later
	// restore succeed.
	robotCreateErrs []error
	// robotGetErr, when non-nil, is returned by GetOrganizationRobot.
	robotGetErr error
	// pushRobotGetErr, when non-nil, is returned by GetOrganizationRobot for a
	// spec.robot robot (not the ownership marker).
	pushRobotGetErr error
	// goneOrgs names orgs deleted out of band (deleteOrgOutOfBand). Robot and
	// prototype calls under such an org answer as Quay 3.17 does: HTTP 400
	// "Organization does not exist: <org>".
	goneOrgs map[string]bool

	// robots records spec.robot robots keyed by "<org>+<shortname>"; the
	// ownership-marker robot stays in markers. Each robot's token is a
	// placeholder the fake assigns on create or regenerate.
	robots map[string]quay.OrganizationRobot
	// nextRobotToken is the source of synthetic placeholder tokens.
	nextRobotToken int
	// repos records each org's repositories by name, in creation order.
	repos map[string][]string
	// repoPerms records user permissions keyed by "<org>/<repo>" then user.
	repoPerms map[string]map[string]string
	// listReposErr, when non-nil, is returned by ListRepositories.
	listReposErr error
	// onCreatePushRobot, when set, runs (unlocked) as a spec.robot robot is
	// created, so a test can observe what was persisted beforehand.
	onCreatePushRobot func()

	// Recorded calls, in order, e.g. "Get:acme", "Create:acme", "Delete:acme".
	calls []string

	// gotCABundle records the caBundle the reconciler's ClientFactory was last
	// invoked with, so a test asserts the spec's CABundle is threaded through to
	// the client factory.
	gotCABundle []byte
}

// newFakeOrgClient returns a fake with the given pre-existing org names.
func newFakeOrgClient(existing ...string) *fakeOrgClient {
	f := &fakeOrgClient{
		existing:   map[string]bool{},
		emails:     map[string]string{},
		markers:    map[string]string{},
		teams:      map[string]quay.Team{},
		teamSync:   map[string]string{},
		prototypes: map[string][]quay.Prototype{},
		robots:     map[string]quay.OrganizationRobot{},
		goneOrgs:   map[string]bool{},
		repos:      map[string][]string{},
		repoPerms:  map[string]map[string]string{},
	}
	for _, name := range existing {
		f.existing[name] = true
	}
	return f
}

func (f *fakeOrgClient) record(call string) {
	f.calls = append(f.calls, call)
}

// notFoundError builds an *APIError that quay.IsNotFound recognizes, so the
// reconciler's create-vs-adopt branch behaves exactly as it would against a real
// 404 from Quay.
func notFoundError(name string) error {
	return &quay.APIError{
		StatusCode: http.StatusNotFound,
		Method:     http.MethodGet,
		Path:       "/api/v1/organization/" + name,
		Message:    "not found",
	}
}

// orgGoneError builds the *APIError Quay 3.17 answers a robot request under a
// missing organization with, body as marina's Quay gave it.
func orgGoneError(method, path, org string) error {
	msg := "Organization does not exist: " + org
	return &quay.APIError{
		StatusCode: http.StatusBadRequest,
		Method:     method,
		Path:       path,
		Message:    msg,
		Body:       `{"message":"` + msg + `"}`,
	}
}

// conflictError builds an *APIError that quay.IsConflict recognizes, mirroring a
// real already-exists response from Quay.
func conflictError(name string) error {
	return &quay.APIError{
		StatusCode: http.StatusConflict,
		Method:     http.MethodPost,
		Path:       "/api/v1/organization/",
		Message:    "organization " + name + " already exists",
	}
}

func (f *fakeOrgClient) GetOrganization(ctx context.Context, name string) (*quay.Organization, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Get:" + name)
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.existing[name] {
		return &quay.Organization{Name: name, Email: f.emails[name]}, nil
	}
	return nil, notFoundError(name)
}

func (f *fakeOrgClient) CreateOrganization(ctx context.Context, name, email string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Create:" + name)
	if f.createErr != nil {
		return f.createErr
	}
	// Simulate a create race: the org "appeared" between GET and POST, so the
	// create returns a conflict and does not mark it as created-by-this-call.
	if f.createRaceExisting == name || f.existing[name] {
		f.existing[name] = true
		return conflictError(name)
	}
	f.existing[name] = true
	f.emails[name] = email
	delete(f.goneOrgs, name)
	return nil
}

func (f *fakeOrgClient) UpdateOrganization(ctx context.Context, name, email string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Update:" + name + ":" + email)
	if f.updateErr != nil {
		return f.updateErr
	}
	f.emails[name] = email
	return nil
}

func (f *fakeOrgClient) DeleteOrganizationIfExists(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("Delete:" + name)
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.existing, name)
	delete(f.emails, name)
	delete(f.markers, name)
	for robot := range f.robots {
		if strings.HasPrefix(robot, name+"+") {
			delete(f.robots, robot)
		}
	}
	return nil
}

func (f *fakeOrgClient) GetOrganizationRobot(ctx context.Context, org, shortname string) (*quay.OrganizationRobot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.goneOrgs[org] {
		f.record("GetRobotGone:" + org + "+" + shortname)
		return nil, orgGoneError(http.MethodGet, "/api/v1/organization/"+org+"/robots/"+shortname, org)
	}
	if shortname != ownerRobotShortname {
		f.record("GetPushRobot:" + org + "+" + shortname)
		if f.pushRobotGetErr != nil {
			return nil, f.pushRobotGetErr
		}
		r, ok := f.robots[org+"+"+shortname]
		if !ok {
			return nil, notFoundError(org + "+" + shortname)
		}
		return &r, nil
	}
	f.record("GetRobot:" + org)
	if f.robotGetErr != nil {
		return nil, f.robotGetErr
	}
	desc, ok := f.markers[org]
	if !ok {
		return nil, notFoundError(org + "+" + shortname)
	}
	return &quay.OrganizationRobot{Name: org + "+" + shortname, Description: desc}, nil
}

func (f *fakeOrgClient) CreateOrganizationRobot(ctx context.Context, org, shortname, description string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.goneOrgs[org] {
		f.record("CreateRobotGone:" + org + "+" + shortname)
		return orgGoneError(http.MethodPut, "/api/v1/organization/"+org+"/robots/"+shortname, org)
	}
	if shortname != ownerRobotShortname {
		f.record("CreatePushRobot:" + org + "+" + shortname)
		if f.onCreatePushRobot != nil {
			f.mu.Unlock()
			f.onCreatePushRobot()
			f.mu.Lock()
		}
		name := org + "+" + shortname
		if _, ok := f.robots[name]; ok {
			return conflictError(name)
		}
		f.nextRobotToken++
		f.robots[name] = quay.OrganizationRobot{Name: name, Description: description, Token: fmt.Sprintf("placeholder-token-%d", f.nextRobotToken)}
		return nil
	}
	f.record("CreateRobot:" + org + ":" + description)
	if len(f.robotCreateErrs) > 0 {
		err := f.robotCreateErrs[0]
		f.robotCreateErrs = f.robotCreateErrs[1:]
		if err != nil {
			return err
		}
	}
	if f.robotCreateErr != nil {
		return f.robotCreateErr
	}
	// Quay's create-robot endpoint is not idempotent: an existing robot is a
	// conflict (the marker is write-once).
	if _, ok := f.markers[org]; ok {
		return conflictError(org + "+" + shortname)
	}
	f.markers[org] = description
	return nil
}

func (f *fakeOrgClient) DeleteOrganizationRobotIfExists(ctx context.Context, org, shortname string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if shortname != ownerRobotShortname {
		f.record("DeletePushRobot:" + org + "+" + shortname)
		name := org + "+" + shortname
		delete(f.robots, name)
		// Quay drops a deleted user's repository permissions with it.
		for _, perms := range f.repoPerms {
			delete(perms, name)
		}
		return nil
	}
	f.record("DeleteRobot:" + org)
	delete(f.markers, org)
	return nil
}

func (f *fakeOrgClient) RegenerateOrganizationRobotToken(ctx context.Context, org, shortname string) (*quay.OrganizationRobot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("RegeneratePushRobot:" + org + "+" + shortname)
	name := org + "+" + shortname
	r, ok := f.robots[name]
	if !ok {
		return nil, notFoundError(name)
	}
	f.nextRobotToken++
	r.Token = fmt.Sprintf("placeholder-token-%d", f.nextRobotToken)
	f.robots[name] = r
	return &r, nil
}

// seedRobot pre-populates a spec.robot-style robot with description and token.
func (f *fakeOrgClient) seedRobot(org, shortname, description, token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := org + "+" + shortname
	f.robots[name] = quay.OrganizationRobot{Name: name, Description: description, Token: token}
}

// regenerateRobotToken simulates an out-of-band token regeneration.
func (f *fakeOrgClient) regenerateRobotToken(org, shortname string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := org + "+" + shortname
	r := f.robots[name]
	f.nextRobotToken++
	r.Token = fmt.Sprintf("placeholder-token-%d", f.nextRobotToken)
	f.robots[name] = r
	return r.Token
}

// deleteRobotOutOfBand removes a robot as an operator would in the Quay UI.
func (f *fakeOrgClient) deleteRobotOutOfBand(org, shortname string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.robots, org+"+"+shortname)
}

// deleteOrgOutOfBand removes an org, its marker, robots and prototypes, as an
// operator deleting it through the Quay API would, and marks it gone so robot
// calls under it answer Quay 3.17's 400 "Organization does not exist".
func (f *fakeOrgClient) deleteOrgOutOfBand(org string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.existing, org)
	delete(f.emails, org)
	delete(f.markers, org)
	delete(f.prototypes, org)
	for robot := range f.robots {
		if strings.HasPrefix(robot, org+"+") {
			delete(f.robots, robot)
		}
	}
	f.goneOrgs[org] = true
}

// robot returns a spec.robot robot and whether it exists.
func (f *fakeOrgClient) robot(org, shortname string) (quay.OrganizationRobot, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.robots[org+"+"+shortname]
	return r, ok
}

// seedRepo adds a repository to the fake org.
func (f *fakeOrgClient) seedRepo(org, repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[org] = append(f.repos[org], repo)
}

// repoPermission returns user's role on org/repo, or "".
func (f *fakeOrgClient) repoPermission(org, repo, user string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.repoPerms[org+"/"+repo][user]
}

// userPrototype returns the prototype delegating to user, and whether one exists.
func (f *fakeOrgClient) userPrototypes(org, user string) []quay.Prototype {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []quay.Prototype
	for _, p := range f.prototypes[org] {
		if p.Delegate.Kind == quay.PrototypeDelegateUser && p.Delegate.Name == user {
			out = append(out, p)
		}
	}
	return out
}

func (f *fakeOrgClient) ListRepositories(ctx context.Context, org string) ([]quay.Repository, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ListRepositories:" + org)
	if f.listReposErr != nil {
		return nil, f.listReposErr
	}
	var out []quay.Repository
	for _, name := range f.repos[org] {
		out = append(out, quay.Repository{Namespace: org, Name: name})
	}
	return out, nil
}

func (f *fakeOrgClient) ListRepositoryUserPermissions(ctx context.Context, ns, repo string) (map[string]quay.RepositoryUserPermission, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ListRepoPerms:" + ns + "/" + repo)
	out := map[string]quay.RepositoryUserPermission{}
	for user, role := range f.repoPerms[ns+"/"+repo] {
		out[user] = quay.RepositoryUserPermission{Name: user, Role: role}
	}
	return out, nil
}

func (f *fakeOrgClient) SetRepositoryUserPermission(ctx context.Context, ns, repo, user, role string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("SetRepoPerm:" + ns + "/" + repo + ":" + user + ":" + role)
	key := ns + "/" + repo
	if f.repoPerms[key] == nil {
		f.repoPerms[key] = map[string]string{}
	}
	f.repoPerms[key][user] = role
	return nil
}

func (f *fakeOrgClient) CreateUserPrototype(ctx context.Context, org, role, delegateUser string) (*quay.Prototype, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CreateUserPrototype:" + org + ":" + delegateUser + ":" + role)
	if f.createPrototypeErr != nil {
		return nil, f.createPrototypeErr
	}
	f.nextPrototypeID++
	p := quay.Prototype{
		ID:       fmt.Sprintf("proto-%d", f.nextPrototypeID),
		Role:     role,
		Delegate: quay.PrototypeDelegate{Name: delegateUser, Kind: quay.PrototypeDelegateUser},
	}
	f.prototypes[org] = append(f.prototypes[org], p)
	return &p, nil
}

// setMarker seeds the ownership-marker robot description for org, so tests can
// simulate an org that already carries (or lacks) this CR's marker.
func (f *fakeOrgClient) setMarker(org, description string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.markers[org] = description
}

// callsContain reports whether the recorded calls include the given call string.
func (f *fakeOrgClient) callsContain(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == call {
			return true
		}
	}
	return false
}

// orgExists reports whether the named org currently exists in the fake.
func (f *fakeOrgClient) orgExists(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.existing[name]
}

// teamKey is the composite map key for the fake's per-team state.
func teamKey(org, team string) string { return org + "/" + team }

func (f *fakeOrgClient) ListTeams(ctx context.Context, org string) (map[string]quay.Team, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ListTeams:" + org)
	if f.listTeamsErr != nil {
		return nil, f.listTeamsErr
	}
	out := map[string]quay.Team{}
	prefix := org + "/"
	for k, t := range f.teams {
		if len(k) > len(prefix) && k[:len(prefix)] == prefix {
			name := k[len(prefix):]
			t.Name = name
			_, t.IsSynced = f.teamSync[k]
			out[name] = t
		}
	}
	return out, nil
}

func (f *fakeOrgClient) UpsertTeam(ctx context.Context, org, team, role, description string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("UpsertTeam:" + org + "/" + team + ":" + role)
	if f.upsertTeamErr != nil {
		return f.upsertTeamErr
	}
	f.teams[teamKey(org, team)] = quay.Team{Name: team, Role: role, Description: description}
	return nil
}

func (f *fakeOrgClient) DeleteTeamIfExists(ctx context.Context, org, team string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeleteTeam:" + org + "/" + team)
	if f.deleteTeamErr != nil {
		return f.deleteTeamErr
	}
	key := teamKey(org, team)
	delete(f.teams, key)
	delete(f.teamSync, key)
	return nil
}

func (f *fakeOrgClient) GetTeamMembers(ctx context.Context, org, team string) (*quay.TeamMembers, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("GetTeamMembers:" + org + "/" + team)
	if _, ok := f.teams[teamKey(org, team)]; !ok {
		return nil, notFoundError(org + "/" + team)
	}
	out := &quay.TeamMembers{Name: team}
	if group, ok := f.teamSync[teamKey(org, team)]; ok {
		out.Synced = &quay.TeamSync{
			Service: "oidc",
			Config:  map[string]any{"group_name": group},
		}
	}
	return out, nil
}

func (f *fakeOrgClient) EnableTeamSyncIfNotSynced(ctx context.Context, org, team, oidcGroup string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("EnableSync:" + org + "/" + team + ":" + oidcGroup)
	if f.enableSyncErr != nil {
		return f.enableSyncErr
	}
	// Idempotent: already bound to the same group is a no-op success.
	if cur, ok := f.teamSync[teamKey(org, team)]; ok && cur == oidcGroup {
		return nil
	}
	f.teamSync[teamKey(org, team)] = oidcGroup
	return nil
}

func (f *fakeOrgClient) DisableTeamSyncIfSynced(ctx context.Context, org, team string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DisableSync:" + org + "/" + team)
	delete(f.teamSync, teamKey(org, team))
	return nil
}

func (f *fakeOrgClient) ListPrototypes(ctx context.Context, org string) ([]quay.Prototype, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ListPrototypes:" + org)
	if f.goneOrgs[org] {
		return nil, orgGoneError(http.MethodGet, "/api/v1/organization/"+org+"/prototypes", org)
	}
	if f.listPrototypesErr != nil {
		return nil, f.listPrototypesErr
	}
	// Return a copy so callers cannot mutate the fake's slice in place.
	return append([]quay.Prototype(nil), f.prototypes[org]...), nil
}

func (f *fakeOrgClient) CreatePrototype(ctx context.Context, org, role, delegateTeam string) (*quay.Prototype, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("CreatePrototype:" + org + ":" + delegateTeam + ":" + role)
	if f.createPrototypeErr != nil {
		return nil, f.createPrototypeErr
	}
	f.nextPrototypeID++
	p := quay.Prototype{
		ID:   fmt.Sprintf("proto-%d", f.nextPrototypeID),
		Role: role,
		Delegate: quay.PrototypeDelegate{
			Name: delegateTeam,
			Kind: quay.PrototypeDelegateTeam,
		},
	}
	f.prototypes[org] = append(f.prototypes[org], p)
	return &p, nil
}

func (f *fakeOrgClient) UpdatePrototype(ctx context.Context, org, prototypeID, role string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("UpdatePrototype:" + org + ":" + prototypeID + ":" + role)
	list := f.prototypes[org]
	for i := range list {
		if list[i].ID == prototypeID {
			list[i].Role = role
			f.prototypes[org] = list
			return nil
		}
	}
	return notFoundError(prototypeID)
}

func (f *fakeOrgClient) DeletePrototypeIfExists(ctx context.Context, org, prototypeID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("DeletePrototype:" + org + ":" + prototypeID)
	list := f.prototypes[org]
	out := list[:0:0]
	for _, p := range list {
		if p.ID != prototypeID {
			out = append(out, p)
		}
	}
	f.prototypes[org] = out
	return nil
}

// seedTeam pre-populates a team (optionally synced to oidcGroup, "" for unsynced)
// with an empty description, simulating a foreign (not controller-created) team.
// Use seedTeamWithDescription to stamp this CR's ownership marker (the heal
// candidate).
func (f *fakeOrgClient) seedTeam(org, team, role, oidcGroup string) {
	f.seedTeamWithDescription(org, team, role, "", oidcGroup)
}

// seedTeamWithDescription pre-populates a team with an explicit description, so a
// test can simulate a controller-created team carrying this CR's managedTeamMarker
// (managedTeamPrefix + the org CR UID) — the heal candidate whose status record was
// lost — or any other foreign-but-described team.
func (f *fakeOrgClient) seedTeamWithDescription(org, team, role, description, oidcGroup string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.teams[teamKey(org, team)] = quay.Team{Name: team, Role: role, Description: description}
	if oidcGroup != "" {
		f.teamSync[teamKey(org, team)] = oidcGroup
	}
}

// teamRole returns a team's recorded role and whether it exists.
func (f *fakeOrgClient) teamRole(org, team string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.teams[teamKey(org, team)]
	return t.Role, ok
}

// teamDescription returns a team's description and whether it exists.
func (f *fakeOrgClient) teamDescription(org, team string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.teams[teamKey(org, team)]
	return t.Description, ok
}

// teamGroup returns a team's bound OIDC group and whether it is synced.
func (f *fakeOrgClient) teamGroup(org, team string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g, ok := f.teamSync[teamKey(org, team)]
	return g, ok
}

// teamPrototype returns the prototype delegating to team and whether one exists.
func (f *fakeOrgClient) teamPrototype(org, team string) (quay.Prototype, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.prototypes[org] {
		if p.Delegate.Kind == quay.PrototypeDelegateTeam && p.Delegate.Name == team {
			return p, true
		}
	}
	return quay.Prototype{}, false
}

// compile-time assertion that the fake satisfies the reconciler's seam.
var _ OrgClient = (*fakeOrgClient)(nil)
