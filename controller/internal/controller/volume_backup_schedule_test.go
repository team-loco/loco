package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func backedUpVolume(backups locov1alpha1.VolumeBackupStatus) *locov1alpha1.Placement {
	app := &locov1alpha1.Placement{}
	app.UID = types.UID("volume")
	app.CreationTimestamp = metav1.NewTime(time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC))
	app.Spec.VolumeSpec = &locov1alpha1.VolumeSpec{}
	app.Status.Backups = &backups
	return app
}

func TestARequestedCopyComesBetweenTheDailyOnes(t *testing.T) {
	now := time.Date(2027, time.January, 10, 12, 0, 0, 0, time.UTC)
	slot := latestSlot("volume", volumeCopyPeriod, now).Truncate(time.Second)
	requested := metav1.NewMicroTime(slot.Add(time.Hour))
	app := backedUpVolume(locov1alpha1.VolumeBackupStatus{
		Copies: []locov1alpha1.VolumeCopy{{Time: metav1.NewTime(slot.Add(time.Minute))}},
	})
	app.Spec.VolumeSpec.BackupRequestedAt = &requested
	backups := app.Status.Backups
	if got := nextVolumeCopy(app); !got.Equal(requested.Time) {
		t.Fatalf("next copy at %s, want the request's time %s", got, requested)
	}
	if got := dueRequest(app, now); got == nil || !got.Equal(&requested) {
		t.Fatalf("the next copy answers %v, want %v", got, requested)
	}
	if got := dueRequest(app, slot.Add(volumeCopyPeriod)); got != nil {
		t.Fatalf("the copy of the next slot answers %v, want the daily one first", got)
	}
	backups.Copies = append(backups.Copies, locov1alpha1.VolumeCopy{Time: metav1.NewTime(requested.Time), Manual: true})
	backups.AnsweredAt = &requested
	if got, want := nextVolumeCopy(app), slot.Add(volumeCopyPeriod); !got.Equal(want) {
		t.Fatalf("next copy at %s, want the next slot %s", got, want)
	}
	again := metav1.NewMicroTime(requested.Add(time.Microsecond))
	app.Spec.VolumeSpec.BackupRequestedAt = &again
	if got := nextVolumeCopy(app); !got.Equal(again.Time) {
		t.Fatalf("next copy at %s, want the second request's time %s", got, again)
	}
}

func TestEveryDailyCopyGoesBeforeARequestedOne(t *testing.T) {
	reader := placementReader()
	var admissions copyAdmissions
	requested, daily := askFor("requested", "", 0), askFor("daily", "", 50)
	requested.requestedAt = &metav1.MicroTime{Time: requested.due}
	for _, request := range []copyRequest{requested, daily} {
		if refusal := mustAdmit(t, &admissions, reader, 0, request); refusal != reasonBackupWaited {
			t.Fatalf("%s got a place of none: %q", request.key.Name, refusal)
		}
	}
	if refusal := mustAdmit(t, &admissions, reader, 1, requested); refusal != reasonBackupWaited {
		t.Fatalf("the requested copy went first: %q", refusal)
	}
	if refusal := mustAdmit(t, &admissions, reader, 1, daily); refusal != "" {
		t.Fatalf("the daily copy was refused: %q", refusal)
	}
}

func TestNextVolumeCopy(t *testing.T) {
	now := time.Date(2027, time.January, 10, 12, 0, 0, 0, time.UTC)
	slot := latestSlot("volume", volumeCopyPeriod, now).Truncate(time.Second)
	age := slot.Sub(backedUpVolume(locov1alpha1.VolumeBackupStatus{}).CreationTimestamp.Time)
	first := slot.Add(-age.Truncate(volumeCopyPeriod))
	copiedAt := func(at time.Time) []locov1alpha1.VolumeCopy {
		return []locov1alpha1.VolumeCopy{{ID: "a", Time: metav1.NewTime(at)}}
	}
	retryAt := func(at time.Time) *locov1alpha1.VolumeBackupFailure {
		return &locov1alpha1.VolumeBackupFailure{RetryAt: metav1.NewTime(at)}
	}
	for name, test := range map[string]struct {
		backups locov1alpha1.VolumeBackupStatus
		want    time.Time
	}{
		"never copied": {locov1alpha1.VolumeBackupStatus{}, first},
		"late for days": {
			locov1alpha1.VolumeBackupStatus{Copies: copiedAt(slot.Add(-49 * time.Hour))}, slot.Add(-48 * time.Hour),
		},
		"copied before the slot": {locov1alpha1.VolumeBackupStatus{Copies: copiedAt(slot.Add(-time.Hour))}, slot},
		"copied in the slot": {
			locov1alpha1.VolumeBackupStatus{Copies: copiedAt(slot)}, slot.Add(volumeCopyPeriod),
		},
		"failed just now": {locov1alpha1.VolumeBackupStatus{Failure: retryAt(now.Add(time.Hour))}, now.Add(time.Hour)},
		"failed before it was due": {
			locov1alpha1.VolumeBackupStatus{
				Copies: copiedAt(slot.Add(-time.Hour)), Failure: retryAt(slot.Add(-time.Minute)),
			}, slot,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := nextVolumeCopy(backedUpVolume(test.backups)); !got.Equal(test.want) {
				t.Fatalf("next copy at %s, want %s", got, test.want)
			}
		})
	}
	created := backedUpVolume(locov1alpha1.VolumeBackupStatus{})
	created.CreationTimestamp = metav1.NewTime(slot.Add(time.Minute))
	if got, want := nextVolumeCopy(created), slot.Add(volumeCopyPeriod); !got.Equal(want) {
		t.Fatalf("a new volume is copied at %s, want %s", got, want)
	}
}

func TestTheTimeLimitFollowsTheDisksSize(t *testing.T) {
	for size, want := range map[string]time.Duration{
		"1Gi":   volumeTimeoutBase + 102*time.Second,
		"100Gi": volumeTimeoutBase + 10240*time.Second,
		"10Ti":  volumeTimeoutMax,
		"8Ei":   volumeTimeoutMax,
	} {
		app := &locov1alpha1.Placement{
			Spec: locov1alpha1.PlacementSpec{VolumeSpec: &locov1alpha1.VolumeSpec{Size: size}},
		}
		if got := volumeTimeout(app, volumeSlowCopy); got != want {
			t.Errorf("limit for %s = %s, want %s", size, got, want)
		}
	}
}

// askFor is the request of a volume that is due at the minute and asks at testAsk.
func askFor(name, node string, dueMinute int) copyRequest {
	return copyRequest{
		key: types.NamespacedName{Name: name}, node: node,
		due: testAsk.Add(time.Duration(dueMinute-60) * time.Minute), at: testAsk,
	}
}

var testAsk = time.Date(2027, time.January, 10, 12, 0, 0, 0, time.UTC)

func mustAdmit(t *testing.T, a *copyAdmissions, reader client.Reader, limit int, request copyRequest) string {
	t.Helper()
	refusal, err := a.admit(t.Context(), reader, limit, request,
		copyOn(request.node, locov1alpha1.VolumeCopySnapshot), func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return refusal
}

func TestARestoreGoesBeforeEveryDailyCopy(t *testing.T) {
	reader := placementReader()
	var admissions copyAdmissions
	daily, restore := askFor("daily", "", 0), askFor("restore", "", 50)
	restore.restores = true
	for _, request := range []copyRequest{daily, restore} {
		if refusal := mustAdmit(t, &admissions, reader, 0, request); refusal != reasonBackupWaited {
			t.Fatalf("%s got a place of none: %q", request.key.Name, refusal)
		}
	}
	if refusal := mustAdmit(t, &admissions, reader, 1, daily); refusal != reasonBackupWaited {
		t.Fatalf("the daily copy went first: %q", refusal)
	}
	if refusal := mustAdmit(t, &admissions, reader, 1, restore); refusal != "" {
		t.Fatalf("the restore was refused: %q", refusal)
	}
}

// The cached read alone has to hold back a volume whose node is busy.
func TestFullCountsTheNodeACopyWaitsFor(t *testing.T) {
	running := backedUpVolume(locov1alpha1.VolumeBackupStatus{Running: copyOn("a", locov1alpha1.VolumeCopyUpload)})
	running.Name = "busy"
	reader, waiting := placementReader(running), askFor("waiting", "a", 0)
	var admissions copyAdmissions
	full := func(request copyRequest) bool {
		t.Helper()
		request.node = ""
		got, err := admissions.full(t.Context(), reader, 2, request)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if full(waiting) {
		t.Fatal("the region has room")
	}
	if refusal := mustAdmit(t, &admissions, reader, 2, waiting); refusal != reasonBackupNodeBusy {
		t.Fatalf("refusal = %q, want the busy node", refusal)
	}
	if !full(waiting) || full(askFor("another", "", 1)) {
		t.Fatal("only the volume on the busy node has to wait")
	}
}

func TestTheCopyThatIsDueLongestGoesFirst(t *testing.T) {
	var admissions copyAdmissions
	reader := placementReader()
	if refusal := mustAdmit(t, &admissions, reader, 1, askFor("holder", "a", 0)); refusal != "" {
		t.Fatal(refusal)
	}
	for _, request := range []copyRequest{askFor("late", "b", 2), askFor("latest", "b", 1), askFor("stuck", "a", 0)} {
		if mustAdmit(t, &admissions, reader, 1, request) == "" {
			t.Fatalf("%s started in a full region", request.key)
		}
	}
	admissions.forget(types.NamespacedName{Name: "holder"})
	busy := backedUpVolume(locov1alpha1.VolumeBackupStatus{Running: copyOn("a", locov1alpha1.VolumeCopyCleanup)})
	busy.Name = "busy"
	reader = placementReader(busy)
	if refusal := mustAdmit(t, &admissions, reader, 1, askFor("late", "b", 2)); refusal != reasonBackupNodeBusy {
		t.Fatalf("refusal = %q, want the node kept for the copy that is due longer", refusal)
	}
	if refusal := mustAdmit(t, &admissions, reader, 1, askFor("other", "c", 3)); refusal != reasonBackupWaited {
		t.Fatalf("refusal = %q, want the only place kept for the copy that is due longer", refusal)
	}
	if refusal := mustAdmit(t, &admissions, reader, 1, askFor("latest", "b", 1)); refusal != "" {
		t.Fatalf("the copy that is due longest has to wait: %q", refusal)
	}
}

// runningCopies is a cache that shows the running copies.
type runningCopies struct {
	client.Reader

	placements []locov1alpha1.Placement
}

func (r runningCopies) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	list.(*locov1alpha1.PlacementList).Items = r.placements //nolint:errcheck // Only Placements are listed.
	return nil
}

// On the first day of backups every volume of the region is due, and each asks four times a minute.
func BenchmarkAskingAmong100000(b *testing.B) {
	const volumes, limit = 100_000, 140
	for name, running := range map[string]int{"full": limit, "one place free": limit - 1} {
		reader := runningCopies{placements: make([]locov1alpha1.Placement, running)}
		for i := range reader.placements {
			app := backedUpVolume(locov1alpha1.VolumeBackupStatus{
				Running: copyOn(fmt.Sprintf("busy-%d", i), locov1alpha1.VolumeCopyUpload),
			})
			app.Name = fmt.Sprintf("running-%d", i)
			reader.placements[i] = *app
		}
		admissions := copyAdmissions{waiting: map[types.NamespacedName]copyRequest{}}
		requests := make([]copyRequest, volumes)
		for i := range requests {
			requests[i] = askFor(fmt.Sprintf("waiting-%d", i), fmt.Sprintf("node-%d", i%limit), i)
			admissions.waiting[requests[i].key] = requests[i]
		}
		b.Run(name, func(b *testing.B) {
			next := 0
			for b.Loop() {
				next = (next + 1) % volumes
				if _, err := admissions.full(b.Context(), reader, limit, requests[next]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestACopyThatStopsAskingLosesItsTurn(t *testing.T) {
	var admissions copyAdmissions
	reader := placementReader()
	mustAdmit(t, &admissions, reader, 0, askFor("gone", "a", 0))
	request := askFor("here", "a", 1)
	request.at = testAsk.Add(volumeWaitForgotten)
	if mustAdmit(t, &admissions, reader, 1, request) == "" {
		t.Fatal("a copy that asked a moment ago keeps its turn")
	}
	request.at = request.at.Add(time.Second)
	if refusal := mustAdmit(t, &admissions, reader, 1, request); refusal != "" {
		t.Fatal(refusal)
	}
}

func copyOn(node string, phase locov1alpha1.VolumeCopyPhase) *locov1alpha1.RunningVolumeCopy {
	return &locov1alpha1.RunningVolumeCopy{Node: node, Phase: phase}
}

func TestAdmitCountsTheCopiesInTheStatus(t *testing.T) {
	const (
		snapshot = locov1alpha1.VolumeCopySnapshot
		cleanup  = locov1alpha1.VolumeCopyCleanup
		prune    = locov1alpha1.VolumeCopyPrune
	)
	type copies = []*locov1alpha1.RunningVolumeCopy
	for name, test := range map[string]struct {
		running copies
		node    string
		want    string
	}{
		"room":                           {copies{copyOn("a", snapshot)}, "b", ""},
		"node taken":                     {copies{copyOn("a", snapshot)}, "a", reasonBackupNodeBusy},
		"node still being cleaned":       {copies{copyOn("a", cleanup)}, "a", reasonBackupNodeBusy},
		"region full":                    {copies{copyOn("a", snapshot), copyOn("b", snapshot)}, "c", reasonBackupWaited},
		"cleanup leaves the region free": {copies{copyOn("a", snapshot), copyOn("b", cleanup)}, "c", ""},
		"disks that several nodes reach": {copies{copyOn("", snapshot)}, "", ""},
		"removals take places":           {copies{copyOn("", prune), copyOn("", prune)}, "a", reasonBackupWaited},
	} {
		t.Run(name, func(t *testing.T) {
			objects := make([]client.Object, 0, len(test.running))
			for i, running := range test.running {
				app := backedUpVolume(locov1alpha1.VolumeBackupStatus{Running: running})
				app.Name = fmt.Sprintf("running-%d", i)
				objects = append(objects, app)
			}
			var admissions copyAdmissions
			got := mustAdmit(t, &admissions, placementReader(objects...), 2, askFor("new", test.node, 0))
			if got != test.want {
				t.Fatalf("refusal = %q, want %q", got, test.want)
			}
		})
	}
}

// The reader never shows the copies admitted here, as a cache that lags behind.
func TestAdmitCountsCopiesTheCacheMisses(t *testing.T) {
	var admissions copyAdmissions
	stale := placementReader()
	admit := func(name, node string) bool {
		t.Helper()
		return mustAdmit(t, &admissions, stale, 2, askFor(name, node, 0)) == ""
	}
	if !admit("one", "a") || admit("two", "a") || !admit("three", "b") || admit("four", "c") {
		t.Fatal("the limits must hold before the cache shows the running copies")
	}
	admissions.forget(types.NamespacedName{Name: "one"})
	if !admit("four", "a") {
		t.Fatal("a finished copy must free its place and its node")
	}
}

func placementReader(objects ...client.Object) client.Reader {
	s := scheme.Scheme
	if err := locov1alpha1.AddToScheme(s); err != nil {
		panic(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objects...).
		WithIndex(&locov1alpha1.Placement{}, runningCopiesIndex, runsCopy).Build()
}

func TestParseVolumeBackupConfig(t *testing.T) {
	const valid = `{"endpoint":"https://s3.example","bucket":"b","region":"r","secretName":"s",` +
		`"snapshotClassName":"c","image":"i","maxConcurrent":1}`
	for raw, want := range map[string]bool{
		"": true, valid: true, "{": false, `{"endpoint":"https://s3.example"}`: false,
		`{"endpoint":"s3.example","bucket":"b","region":"r","secretName":"s","snapshotClassName":"c","image":"i",` +
			`"maxConcurrent":1}`: false,
	} {
		config, err := ParseVolumeBackupConfig(raw)
		if (err == nil) != want || config.Enabled() != (raw == valid) {
			t.Errorf("parse %q = %+v, %v", raw, config, err)
		}
	}
}
