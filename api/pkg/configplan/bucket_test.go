package configplan

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"

	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/internal/locofile"
)

const (
	uploadsBucket = "uploads"
	otherRegion   = "us-va-1"
	bucketKeyName = "LOCO_BUCKET_KEY"
	// fileBucketRules is how a plan shows fileBucket's expiry rules.
	fileBucketRules = "[every object after 365 days, tmp/ after 7 days]"
	tmpFolder       = "tmp/"
	tenGi           = "10Gi"
	// tmpSooner is the warning of fileBucket's tmp/ rule where it deletes sooner.
	tmpSooner = "deletes the objects under tmp/ older than 7 days; they cannot be recovered"
)

func fileBucket() locofile.Bucket {
	return locofile.Bucket{Region: testRegion, Expire: []locofile.BucketExpiryRule{
		{Days: 365}, {Folder: tmpFolder, Days: 7},
	}}
}

func liveBucket(region string, rules ...locofile.BucketExpiryRule) Service {
	return Service{
		Name:           uploadsBucket,
		Type:           resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
		Partial:        testPartial,
		RunningRegions: []string{region},
		State:          State{Bucket: &Bucket{Region: region, Expire: rules}},
	}
}

func bucketInput(buckets map[string]locofile.Bucket, live ...Service) Input {
	in := input(nil, live...)
	in.Buckets = buckets
	return in
}

func TestNewBucketIsACreateOfItsRegionAndRules(t *testing.T) {
	op := onlyOperation(t, compute(t, bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()})))
	if op.Kind != KindCreate || op.Type != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET || op.NeedsDeploy ||
		op.Destructive {
		t.Fatalf("operation = %+v, want a bucket create", op)
	}
	want := []Change{
		{Path: PathExpire, After: fileBucketRules},
		{Path: PathRegion, After: testRegion},
	}
	if !reflect.DeepEqual(op.Changes, want) {
		t.Fatalf("changes = %+v, want %+v", op.Changes, want)
	}
}

func TestBucketMatchingTheFileIsNoOperation(t *testing.T) {
	live := liveBucket(
		testRegion,
		locofile.BucketExpiryRule{Days: 365},
		locofile.BucketExpiryRule{Folder: tmpFolder, Days: 7},
	)
	plan := compute(t, bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()}, live))
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want nothing to do", plan)
	}
}

func TestBucketRuleChangeIsAnUpdateThatKeepsTheBucket(t *testing.T) {
	live := liveBucket(testRegion, locofile.BucketExpiryRule{Days: 3})
	op := onlyOperation(t, compute(t, bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()}, live)))
	if op.Kind != KindUpdate || op.Destructive || len(op.Warnings) != 0 {
		t.Fatalf("operation = %+v, want a non-destructive update that deletes nothing sooner", op)
	}
	want := []Change{{
		Path: PathExpire, Before: "[every object after 3 days]",
		After: fileBucketRules,
	}}
	if !reflect.DeepEqual(op.Changes, want) {
		t.Fatalf("changes = %+v, want %+v", op.Changes, want)
	}
}

func TestBucketSizeLimitChangeIsAnUpdate(t *testing.T) {
	limited := liveBucket(testRegion, fileBucket().Expire...)
	limited.State.Bucket.MaxSizeBytes = new(int64(10 << 30))
	tests := []struct {
		name    string
		maxSize string
		want    Change
	}{
		{name: "raised", maxSize: "2Ti", want: Change{Path: PathMaxSize, Before: tenGi, After: "2Ti"}},
		{name: "unset", maxSize: "", want: Change{Path: PathMaxSize, Before: tenGi}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bucket := fileBucket()
			bucket.MaxSize = tt.maxSize
			op := onlyOperation(t, compute(t, bucketInput(map[string]locofile.Bucket{uploadsBucket: bucket}, limited)))
			if op.Kind != KindUpdate || op.Destructive {
				t.Fatalf("operation = %+v, want a non-destructive update", op)
			}
			if !reflect.DeepEqual(op.Changes, []Change{tt.want}) {
				t.Fatalf("changes = %+v, want %+v", op.Changes, []Change{tt.want})
			}
			want, err := bucket.MaxSizeBytes()
			if err != nil || !reflect.DeepEqual(op.Desired.Bucket.MaxSizeBytes, want) {
				t.Fatalf("desired limit = %v, want %v (%v)", op.Desired.Bucket.MaxSizeBytes, want, err)
			}
		})
	}
}

func TestAnExistingBucketPlansWhateverItsRegionsClusterServes(t *testing.T) {
	storeless := testCluster(testRegion)
	storeless.ObjectStore = false
	bare := testCluster(testRegion)
	bare.Domains = nil
	for name, clusters := range map[string][]appdomain.Cluster{
		"no cluster":      nil,
		"no object store": {storeless},
		"no app domain":   {bare},
	} {
		t.Run(name, func(t *testing.T) {
			in := bucketInput(
				map[string]locofile.Bucket{uploadsBucket: fileBucket()},
				liveBucket(testRegion, fileBucket().Expire...),
			)
			in.Clusters = clusters
			if plan := compute(t, in); len(plan.Operations) != 0 || len(plan.Errors) != 0 {
				t.Fatalf("plan = %+v, want nothing to do for an unchanged bucket", plan)
			}
		})
	}
}

func TestBucketThatIsNotRunningChangesOnlyWithItsFields(t *testing.T) {
	live := liveBucket(testRegion, fileBucket().Expire...)
	live.RunningRegions = nil
	plan := compute(t, bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()}, live))
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want nothing to do for a matching bucket whose placement is not running", plan)
	}
}

func TestBucketRuleThatDeletesSoonerIsDestructive(t *testing.T) {
	tests := []struct {
		name string
		live []locofile.BucketExpiryRule
		want []string
	}{
		{
			name: "new rule",
			live: nil,
			want: []string{
				"deletes every object older than 365 days; they cannot be recovered",
				tmpSooner,
			},
		},
		{
			name: "fewer days for a folder",
			live: []locofile.BucketExpiryRule{{Days: 365}, {Folder: tmpFolder, Days: 30}},
			want: []string{tmpSooner},
		},
		{
			name: "a folder under a rule with more days",
			live: []locofile.BucketExpiryRule{{Days: 365}},
			want: []string{tmpSooner},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			live := liveBucket(testRegion, tt.live...)
			in := bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()}, live)
			op := onlyOperation(t, compute(t, in))
			if !op.Destructive || !reflect.DeepEqual(op.Warnings, tt.want) {
				t.Fatalf("operation = %+v, want a destructive update warning %v", op, tt.want)
			}
		})
	}
}

func TestLoweringABucketsSizeLimitWarnsButKeepsObjects(t *testing.T) {
	live := liveBucket(testRegion, fileBucket().Expire...)
	live.State.Bucket.MaxSizeBytes = new(int64(50 << 30))
	bucket := fileBucket()
	bucket.MaxSize = tenGi
	op := onlyOperation(t, compute(t, bucketInput(map[string]locofile.Bucket{uploadsBucket: bucket}, live)))
	want := []string{"refuses writes while the bucket holds more than 10Gi"}
	if op.Destructive || !reflect.DeepEqual(op.Warnings, want) {
		t.Fatalf("operation = %+v, want a non-destructive update warning %v", op, want)
	}
}

func TestDeletingABucketWarnsThatItsObjectsGo(t *testing.T) {
	op := onlyOperation(t, compute(t, bucketInput(nil, liveBucket(testRegion))))
	want := []string{"deletes every object in the bucket; they cannot be recovered"}
	if op.Kind != KindDelete || !op.Destructive || !reflect.DeepEqual(op.Warnings, want) {
		t.Fatalf("operation = %+v, want a destructive delete warning %v", op, want)
	}
}

func TestMovingABucketToAnotherRegionIsAnError(t *testing.T) {
	in := bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()}, liveBucket(otherRegion))
	in.Clusters = append(in.Clusters, testCluster(otherRegion))
	planErr := onlyError(t, compute(t, in), ErrBucketRegionFixed)
	if planErr.Path != PathRegion {
		t.Fatalf("error path = %q, want %q", planErr.Path, PathRegion)
	}
}

func TestBucketOfAnotherEnvironmentIsAddedToThisOne(t *testing.T) {
	live := Service{
		Name:      uploadsBucket,
		Type:      resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
		Partial:   testPartial,
		Elsewhere: true,
	}
	op := onlyOperation(t, compute(t, bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()}, live)))
	if op.Kind != KindUpdate || op.Destructive {
		t.Fatalf("operation = %+v, want an update that adds the bucket here", op)
	}
	want := []Change{
		{Path: PathExpire, After: fileBucketRules},
		{Path: PathRegion, After: testRegion},
	}
	if !reflect.DeepEqual(op.Changes, want) {
		t.Fatalf("changes = %+v, want %+v", op.Changes, want)
	}
}

func TestDroppedBucketIsADestructiveDelete(t *testing.T) {
	op := onlyOperation(t, compute(t, bucketInput(nil, liveBucket(testRegion))))
	if op.Kind != KindDelete || !op.Destructive || op.Type != resourcev1.ResourceType_RESOURCE_TYPE_BUCKET {
		t.Fatalf("operation = %+v, want a destructive bucket delete", op)
	}
}

func TestBucketNameAServiceUsesIsAKindChange(t *testing.T) {
	live := Service{Name: uploadsBucket, Partial: testPartial, RunningRegions: []string{testRegion}, State: liveState()}
	onlyError(t, compute(t, bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()}, live)), ErrKindChanged)
}

func TestBucketRegionNeedsAClusterWithAnObjectStoreAndAnAppDomain(t *testing.T) {
	in := bucketInput(map[string]locofile.Bucket{uploadsBucket: {Region: otherRegion}})
	onlyError(t, compute(t, in), ErrUnknownRegion)

	storeless := testCluster(otherRegion)
	storeless.ObjectStore = false
	in.Clusters = append(in.Clusters, storeless)
	onlyError(t, compute(t, in), ErrBucketNoObjectStore)

	in.Clusters[len(in.Clusters)-1] = appdomain.Cluster{Name: "bare", Region: otherRegion, ObjectStore: true}
	onlyError(t, compute(t, in), ErrBucketNoAppDomain)

	const dotted = "us.ca"
	in = bucketInput(map[string]locofile.Bucket{uploadsBucket: {Region: dotted}})
	in.Clusters = append(in.Clusters, testCluster(dotted))
	onlyError(t, compute(t, in), ErrBucketRegionNotDNS)
}

func TestReferencesToABucketResolve(t *testing.T) {
	web := fileService()
	web.Env = map[string]string{
		"S3_BUCKET": "${{ uploads.S3_BUCKET }}",
		"S3_KEY":    "${{ uploads.S3_SECRET_ACCESS_KEY }}",
	}
	in := bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()})
	in.Services = map[string]locofile.Service{webService: web}

	plan := compute(t, in)
	if len(plan.Errors) != 0 {
		t.Fatalf("errors = %v, want the new bucket's outputs to resolve", plan.Errors)
	}
	if got := plan.Resolved[webService].Plain["S3_BUCKET"]; got != uploadsBucket {
		t.Fatalf("S3_BUCKET = %q, want %q", got, uploadsBucket)
	}
	if _, secret := plan.Resolved[webService].Secret["S3_KEY"]; !secret {
		t.Fatalf("resolved = %+v, want S3_KEY among the secret variables", plan.Resolved[webService])
	}

	existing := varref.Target{Bucket: &varref.Bucket{
		Endpoint: "https://s3." + testRegion + ".example.com", Name: uploadsBucket + "-1a2b3c4d", Region: testRegion,
		AccessKeyID: "AKID", SecretKeyName: bucketKeyName,
	}}
	resolved, errs := ResolveReferences(
		varref.Environment{Resources: map[string]varref.Target{uploadsBucket: existing}},
		nil, testMaxSecretBytes, plan.Desired,
	)
	if len(errs) != 0 || resolved[webService].Secret["S3_KEY"] != "${{ secrets."+bucketKeyName+" }}" {
		t.Fatalf("resolved = %+v, %v, want the existing bucket's secret key reference", resolved, errs)
	}

	web.Env = map[string]string{"S3_PORT": "${{ uploads.PORT }}"}
	in.Services = map[string]locofile.Service{webService: web}
	onlyError(t, compute(t, in), varref.ErrUnknownOutput)
}

func TestPlanCountsTheSecretKeyOfABucketTheApplyCreates(t *testing.T) {
	web := fileService()
	web.Env = map[string]string{"S3_KEY": "${{ uploads.S3_SECRET_ACCESS_KEY }}"}
	needed := int64(len("S3_KEY") + BucketSecretKeyBytes)
	for _, limit := range []int64{needed, needed - 1} {
		in := bucketInput(map[string]locofile.Bucket{uploadsBucket: fileBucket()})
		in.Services = map[string]locofile.Service{webService: web}
		in.MaxSecretBytes = limit
		plan := compute(t, in)
		refused := slices.ContainsFunc(plan.Errors, func(planErr Error) bool {
			return errors.Is(planErr.Err, ErrSecretsTooLarge)
		})
		if refused != (limit < needed) {
			t.Fatalf("limit %d: errors = %v, want a refusal only below %d bytes", limit, plan.Errors, needed)
		}
	}
}
