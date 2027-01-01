package service

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	genDb "github.com/team-loco/loco/api/gen/db"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

func placedBox(resourceID uuid.UUID, x, y int32) *environmentv1.ServiceMapBox {
	return &environmentv1.ServiceMapBox{
		ResourceId: resourceID.String(), Position: &environmentv1.ServiceMapPosition{X: x, Y: y},
	}
}

func iconBox(resourceID uuid.UUID, icon environmentv1.ServiceMapIcon) *environmentv1.ServiceMapBox {
	return &environmentv1.ServiceMapBox{ResourceId: resourceID.String(), Icon: icon}
}

func (u membershipUser) saveBoxes(t *testing.T, environmentID string, boxes ...*environmentv1.ServiceMapBox) error {
	t.Helper()
	_, err := u.clients.Environment.SaveServiceMapBoxes(t.Context(), &environmentv1.SaveServiceMapBoxesRequest{
		EnvironmentId: environmentID, Boxes: boxes,
	})
	return err
}

func (u membershipUser) clearPositions(t *testing.T, environmentID string) error {
	t.Helper()
	_, err := u.clients.Environment.ClearServiceMapPositions(t.Context(),
		&environmentv1.ClearServiceMapPositionsRequest{EnvironmentId: environmentID})
	return err
}

// assertBoxes checks the boxes the user reads, in any order.
func (u membershipUser) assertBoxes(t *testing.T, environmentID string, want ...*environmentv1.ServiceMapBox) {
	t.Helper()
	got, err := u.clients.Environment.ListServiceMapBoxes(t.Context(),
		&environmentv1.ListServiceMapBoxesRequest{EnvironmentId: environmentID})
	if err != nil {
		t.Fatalf("%s lists the boxes: %v", u.subject, err)
	}
	byResource := func(a, b *environmentv1.ServiceMapBox) int { return cmp.Compare(a.GetResourceId(), b.GetResourceId()) }
	equal := func(a, b *environmentv1.ServiceMapBox) bool { return proto.Equal(a, b) }
	boxes := slices.SortedFunc(slices.Values(got.GetBoxes()), byResource)
	if !slices.EqualFunc(boxes, slices.SortedFunc(slices.Values(want), byResource), equal) {
		t.Errorf("%s reads %v, want %v", u.subject, boxes, want)
	}
}

func position(x, y int32) *environmentv1.ServiceMapPosition {
	return &environmentv1.ServiceMapPosition{X: x, Y: y}
}

func (u membershipUser) saveInternet(
	t *testing.T, environmentID string, at *environmentv1.ServiceMapPosition, unplaced bool,
) error {
	t.Helper()
	_, err := u.clients.Environment.SaveServiceMapBoxes(t.Context(), &environmentv1.SaveServiceMapBoxesRequest{
		EnvironmentId: environmentID, Internet: at, InternetUnplaced: unplaced,
	})
	return err
}

// assertInternet checks where the user reads the Internet's box, nil for a box with no saved place.
func (u membershipUser) assertInternet(t *testing.T, environmentID string, want *environmentv1.ServiceMapPosition) {
	t.Helper()
	got, err := u.clients.Environment.ListServiceMapBoxes(t.Context(),
		&environmentv1.ListServiceMapBoxesRequest{EnvironmentId: environmentID})
	if err != nil {
		t.Fatalf("%s lists the boxes: %v", u.subject, err)
	}
	if !proto.Equal(got.GetInternet(), want) {
		t.Errorf("%s reads the Internet at %v, want %v", u.subject, got.GetInternet(), want)
	}
}

func TestServiceMapBoxesAccess(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	first, second := o.sharedResource(t, "first"), o.sharedResource(t, "second")
	grant := func(subject string, entity genDb.EntityType, id uuid.UUID, scopes ...genDb.Scope) membershipUser {
		user := o.api.signUp(t, subject)
		for _, scope := range scopes {
			if err := o.api.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
				UserID: user.id, EntityType: entity, EntityID: id, Scope: scope,
			}); err != nil {
				t.Fatal(err)
			}
		}
		return user
	}
	workspace := uuid.MustParse(o.shared)
	writer := grant("writer", genDb.EntityTypeWorkspace, workspace, genDb.ScopeRead, genDb.ScopeWrite)
	reader := grant("reader", genDb.EntityTypeWorkspace, workspace, genDb.ScopeRead)
	resourceWriter := grant("resource-writer", genDb.EntityTypeResource, first, genDb.ScopeRead, genDb.ScopeWrite)
	outsider := grant("outsider", genDb.EntityTypeWorkspace, uuid.MustParse(o.sibling),
		genDb.ScopeRead, genDb.ScopeWrite)

	boxes := []*environmentv1.ServiceMapBox{placedBox(first, 10, -20), placedBox(second, 300, 40)}
	if err := writer.saveBoxes(t, environment, boxes...); err != nil {
		t.Fatalf("a workspace writer saves: %v", err)
	}
	if err := writer.saveInternet(t, environment, position(-280, 15), false); err != nil {
		t.Fatalf("a workspace writer places the Internet: %v", err)
	}
	for _, tc := range []struct {
		user membershipUser
		want connect.Code
	}{
		{reader, connect.CodePermissionDenied},
		{resourceWriter, connect.CodeNotFound},
		{outsider, connect.CodeNotFound},
	} {
		if err := tc.user.saveBoxes(t, environment, placedBox(first, 0, 0)); codeOf(err) != tc.want {
			t.Errorf("%s saves: %v, want %v", tc.user.subject, err, tc.want)
		}
		if err := tc.user.saveInternet(t, environment, position(0, 0), false); codeOf(err) != tc.want {
			t.Errorf("%s places the Internet: %v, want %v", tc.user.subject, err, tc.want)
		}
		if err := tc.user.clearPositions(t, environment); codeOf(err) != tc.want {
			t.Errorf("%s clears: %v, want %v", tc.user.subject, err, tc.want)
		}
	}
	reader.assertBoxes(t, environment, boxes...)
	resourceWriter.assertBoxes(t, environment, boxes[0])
	reader.assertInternet(t, environment, position(-280, 15))
	resourceWriter.assertInternet(t, environment, position(-280, 15))

	list := func(environmentID string) error {
		_, err := outsider.clients.Environment.ListServiceMapBoxes(t.Context(),
			&environmentv1.ListServiceMapBoxesRequest{EnvironmentId: environmentID})
		return err
	}
	hidden, missing := list(environment), list(uuid.NewString())
	if codeOf(hidden) != connect.CodeNotFound || missing == nil || hidden.Error() != missing.Error() {
		t.Errorf("a hidden environment answers %v, a missing one %v", hidden, missing)
	}
}

func TestSaveServiceMapBoxesRefusesResourcesTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	siblingEnvironment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.sibling)).String()
	readable, unreadable := o.sharedResource(t, "readable"), o.sharedResource(t, "unreadable")
	// Write on a workspace does not include read, so this caller reads one resource of it.
	user := o.api.signUp(t, "writes-reads-one")
	for _, scope := range []genDb.AddUserScopeParams{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: uuid.MustParse(o.shared), Scope: genDb.ScopeWrite},
		{EntityType: genDb.EntityTypeResource, EntityID: readable, Scope: genDb.ScopeRead},
	} {
		scope.UserID = user.id
		if err := o.api.queries.AddUserScope(t.Context(), scope); err != nil {
			t.Fatal(err)
		}
	}
	if err := user.saveBoxes(t, environment, placedBox(readable, 1, 2)); err != nil {
		t.Fatalf("save the readable resource: %v", err)
	}
	hidden := user.saveBoxes(t, environment, placedBox(readable, 7, 7), placedBox(unreadable, 3, 4))
	unknown := user.saveBoxes(t, environment, placedBox(readable, 7, 7), placedBox(uuid.New(), 3, 4))
	if codeOf(hidden) != connect.CodeNotFound || unknown == nil || hidden.Error() != unknown.Error() {
		t.Errorf("an unreadable resource answers %v, an unknown one %v", hidden, unknown)
	}
	foreign := o.owner.saveBoxes(t, siblingEnvironment, placedBox(readable, 3, 4))
	if codeOf(foreign) != connect.CodeNotFound {
		t.Errorf("a resource of another workspace: %v", foreign)
	}
	o.owner.assertBoxes(t, environment, placedBox(readable, 1, 2))
	o.owner.assertBoxes(t, siblingEnvironment)
}

func TestSaveServiceMapBoxesKeepsWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	names := []string{"a", "b", "c", "d"}
	resources := make([]uuid.UUID, len(names))
	for i, name := range names {
		resources[i] = o.sharedResource(t, name)
	}
	last := func(i int) *environmentv1.ServiceMapBox { return placedBox(resources[i], int32(i), 19) }

	// Each writer moves its own box and, in opposite orders, two boxes both of them move.
	var writers sync.WaitGroup
	for writer := range 2 {
		writers.Go(func() {
			for round := range int32(20) {
				boxes := []*environmentv1.ServiceMapBox{
					placedBox(resources[2], 2, round),
					placedBox(resources[3], 3, round),
					placedBox(resources[writer], int32(writer), round),
				}
				if writer == 1 {
					slices.Reverse(boxes)
				}
				if err := o.owner.saveBoxes(t, environment, boxes...); err != nil {
					t.Errorf("writer %d: %v", writer, err)
				}
			}
		})
	}
	writers.Wait()
	o.owner.assertBoxes(t, environment, last(0), last(1), last(2), last(3))

	if err := o.owner.saveBoxes(t, environment,
		iconBox(resources[0], environmentv1.ServiceMapIcon_SERVICE_MAP_ICON_API)); err != nil {
		t.Fatal(err)
	}
	if err := o.owner.saveBoxes(t, environment, placedBox(resources[0], 5, 6)); err != nil {
		t.Fatal(err)
	}
	both := placedBox(resources[0], 5, 6)
	both.Icon = environmentv1.ServiceMapIcon_SERVICE_MAP_ICON_API
	o.owner.assertBoxes(t, environment, both, last(1), last(2), last(3))

	if err := o.owner.clearPositions(t, environment); err != nil {
		t.Fatal(err)
	}
	o.owner.assertBoxes(t, environment, iconBox(resources[0], environmentv1.ServiceMapIcon_SERVICE_MAP_ICON_API))
}

func TestClearServiceMapPositionsClearsABoxWhoseIconIsBeingSaved(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	resource := o.sharedResource(t, "a")
	if err := o.owner.saveBoxes(t, environment, placedBox(resource, 1, 2)); err != nil {
		t.Fatal(err)
	}
	saving, err := o.api.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = saving.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err = saving.Exec(t.Context(),
		"UPDATE service_map_boxes SET icon = 'api' WHERE resource_id = $1", resource); err != nil {
		t.Fatal(err)
	}

	cleared := make(chan error, 1)
	go func() { cleared <- o.owner.clearPositions(t, environment) }()
	waitForBlocked(t, o.api.pool, "ClearServiceMapPositions")
	if err = saving.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = <-cleared; err != nil {
		t.Fatal(err)
	}
	o.owner.assertBoxes(t, environment, iconBox(resource, environmentv1.ServiceMapIcon_SERVICE_MAP_ICON_API))
}

func TestClearServiceMapPositionsLocksBoxesInTheOrderSavesDo(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	resources := []uuid.UUID{o.sharedResource(t, "a"), o.sharedResource(t, "b")}
	slices.SortFunc(resources, func(a, b uuid.UUID) int { return cmp.Compare(a.String(), b.String()) })
	// The table holds the second box before the first.
	for _, resource := range []uuid.UUID{resources[1], resources[0]} {
		if err := o.owner.saveBoxes(t, environment, placedBox(resource, 1, 2)); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.owner.saveInternet(t, environment, position(1, 2), false); err != nil {
		t.Fatal(err)
	}
	saving, err := o.api.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = saving.Rollback(context.WithoutCancel(t.Context())) }()
	move := func(resource uuid.UUID) {
		t.Helper()
		_, moveErr := saving.Exec(t.Context(), "UPDATE service_map_boxes SET x = 3 WHERE resource_id = $1", resource)
		if moveErr != nil {
			t.Fatal(moveErr)
		}
	}
	move(resources[0])
	cleared := make(chan error, 1)
	go func() { cleared <- o.owner.clearPositions(t, environment) }()
	waitForBlocked(t, o.api.pool, "ClearServiceMapPositions")
	move(resources[1])
	if _, err = saving.Exec(t.Context(), "UPDATE service_map_internet SET x = 3"); err != nil {
		t.Fatal(err)
	}
	if err = saving.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = <-cleared; err != nil {
		t.Fatal(err)
	}
	o.owner.assertBoxes(t, environment)
	o.owner.assertInternet(t, environment, nil)
}

func TestSaveServiceMapBoxesPlacesTheInternet(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	resource := o.sharedResource(t, "a")
	for _, step := range []struct {
		name     string
		at       *environmentv1.ServiceMapPosition
		unplaced bool
		want     *environmentv1.ServiceMapPosition
	}{
		{"an automatic place fills an empty one", position(-280, 0), true, position(-280, 0)},
		{"a move replaces it", position(-300, 50), false, position(-300, 50)},
		{"an automatic place leaves a stored one", position(-280, 0), true, position(-300, 50)},
		{"a move to the origin is stored", position(0, 0), false, position(0, 0)},
	} {
		if err := o.owner.saveInternet(t, environment, step.at, step.unplaced); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		o.owner.assertInternet(t, environment, step.want)
	}
	if err := o.owner.saveBoxes(t, environment, placedBox(resource, 1, 2)); err != nil {
		t.Fatal(err)
	}
	o.owner.assertInternet(t, environment, position(0, 0))

	_, err := o.owner.clients.Environment.SaveServiceMapBoxes(t.Context(), &environmentv1.SaveServiceMapBoxesRequest{
		EnvironmentId: environment, Boxes: []*environmentv1.ServiceMapBox{placedBox(uuid.New(), 7, 7)},
		Internet: position(7, 7),
	})
	if codeOf(err) != connect.CodeNotFound {
		t.Errorf("a save with an unknown resource: %v, want not found", err)
	}
	o.owner.assertInternet(t, environment, position(0, 0))
	err = o.owner.saveInternet(t, environment, position(100_001, 0), false)
	if codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("the Internet too far right: %v, want invalid argument", err)
	}

	if err = o.owner.clearPositions(t, environment); err != nil {
		t.Fatal(err)
	}
	o.owner.assertInternet(t, environment, nil)
	if err = o.owner.saveInternet(t, environment, position(5, 6), false); err != nil {
		t.Fatal(err)
	}
	if err = o.owner.clearPositions(t, environment); err != nil {
		t.Fatalf("clear a map where only the Internet is placed: %v", err)
	}
	o.owner.assertInternet(t, environment, nil)
}

func TestOverlappingSavesOfTheInternetDoNotDeadlock(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	resources := []uuid.UUID{o.sharedResource(t, "a"), o.sharedResource(t, "b")}
	var people sync.WaitGroup
	for person := range 2 {
		people.Go(func() {
			for round := range int32(20) {
				req := &environmentv1.SaveServiceMapBoxesRequest{
					EnvironmentId: environment,
					Boxes: []*environmentv1.ServiceMapBox{
						placedBox(resources[person], 1, round), placedBox(resources[1-person], 2, round),
					},
					// One person moves the Internet and the other sends its automatic place.
					Internet: position(int32(person), round), InternetUnplaced: person == 1,
				}
				if _, err := o.owner.clients.Environment.SaveServiceMapBoxes(t.Context(), req); err != nil {
					t.Errorf("person %d saves: %v", person, err)
				}
			}
		})
	}
	people.Wait()
	o.owner.assertInternet(t, environment, position(0, 19))

	people.Go(func() {
		for range 20 {
			if err := o.owner.clearPositions(t, environment); err != nil {
				t.Errorf("clear: %v", err)
			}
		}
	})
	people.Go(func() {
		for range 20 {
			if err := o.owner.saveInternet(t, environment, position(3, 3), false); err != nil {
				t.Errorf("save: %v", err)
			}
		}
	})
	people.Wait()
}

// waitForBlocked waits until the named query waits for another transaction.
func waitForBlocked(t *testing.T, pool *pgxpool.Pool, query string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var blocked bool
		err := pool.QueryRow(t.Context(), `
SELECT EXISTS (SELECT FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%name: ' || $1 || ' :%')`,
			query,
		).Scan(&blocked)
		if err != nil {
			t.Fatalf("read activity: %v", err)
		}
		if blocked {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never waited for another transaction", query)
}

func TestSaveServiceMapBoxesFillsOnlyEmptyPlaces(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	a, b, c := o.sharedResource(t, "a"), o.sharedResource(t, "b"), o.sharedResource(t, "c")
	// Both people start from the automatic map. One moves a and the other b, and each sends the rest as seen.
	save := func(moved *environmentv1.ServiceMapBox, unplaced ...*environmentv1.ServiceMapBox) {
		t.Helper()
		req := &environmentv1.SaveServiceMapBoxesRequest{EnvironmentId: environment, Boxes: append(unplaced, moved)}
		for _, box := range unplaced {
			req.UnplacedIds = append(req.UnplacedIds, box.GetResourceId())
		}
		if _, err := o.owner.clients.Environment.SaveServiceMapBoxes(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	marked := iconBox(c, environmentv1.ServiceMapIcon_SERVICE_MAP_ICON_WEB)
	if err := o.owner.saveBoxes(t, environment, marked); err != nil {
		t.Fatal(err)
	}
	save(placedBox(a, 500, 500), placedBox(b, 200, 0), placedBox(c, 400, 0))
	save(placedBox(b, 700, 700), placedBox(a, 0, 0), placedBox(c, 9, 9))
	marked.Position = &environmentv1.ServiceMapPosition{X: 400, Y: 0}
	o.owner.assertBoxes(t, environment, placedBox(a, 500, 500), placedBox(b, 700, 700), marked)
}

func TestServiceMapBoxesGoWithTheirEnvironmentAndResource(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	production := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	created, err := o.owner.clients.Environment.CreateEnvironment(t.Context(),
		&environmentv1.CreateEnvironmentRequest{WorkspaceId: o.shared, Name: stagingName})
	if err != nil {
		t.Fatal(err)
	}
	staging := created.GetEnvironmentId()
	kept, deleted := o.sharedResource(t, "kept"), o.sharedResource(t, "deleted")
	for _, environment := range []string{production, staging} {
		if err = o.owner.saveBoxes(t, environment, placedBox(kept, 1, 1), placedBox(deleted, 2, 2)); err != nil {
			t.Fatal(err)
		}
		if err = o.owner.saveInternet(t, environment, position(8, 8), false); err != nil {
			t.Fatal(err)
		}
	}
	if err = o.owner.clearPositions(t, staging); err != nil {
		t.Fatal(err)
	}
	o.owner.assertBoxes(t, staging)
	o.owner.assertInternet(t, staging, nil)
	o.owner.assertBoxes(t, production, placedBox(kept, 1, 1), placedBox(deleted, 2, 2))
	o.owner.assertInternet(t, production, position(8, 8))
	if err = o.owner.saveBoxes(t, staging, placedBox(kept, 3, 3)); err != nil {
		t.Fatal(err)
	}
	if err = o.owner.saveInternet(t, staging, position(3, 3), false); err != nil {
		t.Fatal(err)
	}
	if err = o.api.queries.DeleteResource(t.Context(), deleted); err != nil {
		t.Fatal(err)
	}
	o.owner.assertBoxes(t, production, placedBox(kept, 1, 1))
	if _, err = o.owner.clients.Environment.DeleteEnvironment(t.Context(),
		&environmentv1.DeleteEnvironmentRequest{EnvironmentId: staging}); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err = o.api.pool.QueryRow(t.Context(), "SELECT count(*) FROM service_map_boxes").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("%d boxes are left, want 1", rows)
	}
	if err = o.api.pool.QueryRow(t.Context(), "SELECT count(*) FROM service_map_internet").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("%d Internet places are left, want 1", rows)
	}
}

func TestSaveServiceMapBoxesValidatesEachBox(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	environment := testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String()
	resource := o.sharedResource(t, "svc")
	tooMany := make([]*environmentv1.ServiceMapBox, 501)
	for i := range tooMany {
		tooMany[i] = placedBox(uuid.New(), 0, 0)
	}
	for name, boxes := range map[string][]*environmentv1.ServiceMapBox{
		"no boxes":        nil,
		"too many boxes":  tooMany,
		"nothing changed": {{ResourceId: resource.String()}},
		"unknown icon":    {iconBox(resource, 99)},
		"one box twice":   {placedBox(resource, 1, 1), placedBox(resource, 2, 2)},
		"too far right":   {placedBox(resource, 100_001, 0)},
		"too far up":      {placedBox(resource, 0, -100_001)},
	} {
		if err := o.owner.saveBoxes(t, environment, boxes...); codeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid argument", name, err)
		}
	}
	for value := range environmentv1.ServiceMapIcon_name {
		icon := environmentv1.ServiceMapIcon(value)
		if icon == environmentv1.ServiceMapIcon_SERVICE_MAP_ICON_UNSPECIFIED {
			continue
		}
		if err := o.owner.saveBoxes(t, environment, iconBox(resource, icon)); err != nil {
			t.Errorf("save %v: %v", icon, err)
		}
		o.owner.assertBoxes(t, environment, iconBox(resource, icon))
	}
}
