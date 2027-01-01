package controller

import (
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
	app.Status.Backups = &backups
	return app
}

func TestNextVolumeCopy(t *testing.T) {
	now := time.Date(2027, time.January, 10, 12, 0, 0, 0, time.UTC)
	slot := latestSlot("volume", volumeCopyPeriod, now).Truncate(time.Second)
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
		"never copied":           {locov1alpha1.VolumeBackupStatus{}, slot},
		"copied before the slot": {locov1alpha1.VolumeBackupStatus{Copies: copiedAt(slot.Add(-time.Hour))}, slot},
		"copied in the slot": {
			locov1alpha1.VolumeBackupStatus{Copies: copiedAt(slot)}, slot.Add(volumeCopyPeriod),
		},
		"failed just now":      {locov1alpha1.VolumeBackupStatus{Failure: retryAt(now.Add(time.Hour))}, now.Add(time.Hour)},
		"failed on an old day": {locov1alpha1.VolumeBackupStatus{Failure: retryAt(slot.Add(-time.Hour))}, slot},
	} {
		t.Run(name, func(t *testing.T) {
			if got := nextVolumeCopy(backedUpVolume(test.backups), now); !got.Equal(test.want) {
				t.Fatalf("next copy at %s, want %s", got, test.want)
			}
		})
	}
	created := backedUpVolume(locov1alpha1.VolumeBackupStatus{})
	created.CreationTimestamp = metav1.NewTime(slot.Add(time.Minute))
	if got, want := nextVolumeCopy(created, slot.Add(time.Hour)), slot.Add(volumeCopyPeriod); !got.Equal(want) {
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

// The cached read alone has to hold back a volume whose node is busy.
func TestFullCountsTheNodeACopyWaitsFor(t *testing.T) {
	running := backedUpVolume(locov1alpha1.VolumeBackupStatus{Running: copyOn("a", locov1alpha1.VolumeCopyUpload)})
	running.Name = "busy"
	reader, waiting := placementReader(running), types.NamespacedName{Name: "waiting"}
	var admissions copyAdmissions
	full := func(key types.NamespacedName) bool {
		t.Helper()
		got, err := admissions.full(t.Context(), reader, 2, key)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if full(waiting) {
		t.Fatal("the region has room")
	}
	admitted, err := admissions.admit(t.Context(), reader, 2, waiting, copyOn("a", locov1alpha1.VolumeCopySnapshot),
		func() error { return nil })
	if err != nil || admitted {
		t.Fatalf("admitted = %t, %v, want the busy node to refuse", admitted, err)
	}
	if !full(waiting) || full(types.NamespacedName{Name: "another"}) {
		t.Fatal("only the volume on the busy node has to wait")
	}
}

func copyOn(node string, phase locov1alpha1.VolumeCopyPhase) *locov1alpha1.RunningVolumeCopy {
	return &locov1alpha1.RunningVolumeCopy{Node: node, Phase: phase}
}

func TestAdmitCountsTheCopiesInTheStatus(t *testing.T) {
	const snapshot, cleanup = locov1alpha1.VolumeCopySnapshot, locov1alpha1.VolumeCopyCleanup
	type copies = []*locov1alpha1.RunningVolumeCopy
	for name, test := range map[string]struct {
		running copies
		node    string
		want    bool
	}{
		"room":                           {copies{copyOn("a", snapshot)}, "b", true},
		"node taken":                     {copies{copyOn("a", snapshot)}, "a", false},
		"node still being cleaned":       {copies{copyOn("a", cleanup)}, "a", false},
		"region full":                    {copies{copyOn("a", snapshot), copyOn("b", snapshot)}, "c", false},
		"cleanup leaves the region free": {copies{copyOn("a", snapshot), copyOn("b", cleanup)}, "c", true},
		"disks that several nodes reach": {copies{copyOn("", snapshot)}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			objects := make([]client.Object, 0, len(test.running))
			for i, running := range test.running {
				app := backedUpVolume(locov1alpha1.VolumeBackupStatus{Running: running})
				app.Name = fmt.Sprintf("running-%d", i)
				objects = append(objects, app)
			}
			var admissions copyAdmissions
			got, err := admissions.admit(t.Context(), placementReader(objects...), 2, types.NamespacedName{Name: "new"},
				copyOn(test.node, snapshot), func() error { return nil })
			if err != nil || got != test.want {
				t.Fatalf("admitted = %t, %v, want %t", got, err, test.want)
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
		admitted, err := admissions.admit(t.Context(), stale, 2, types.NamespacedName{Name: name},
			copyOn(node, locov1alpha1.VolumeCopySnapshot), func() error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		return admitted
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
