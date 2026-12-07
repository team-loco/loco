package clickhouse

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

// bucketCounts is one bucket's trace count, error count, p50 and p95.
type bucketCounts [4]uint64

func countsOf(bucket *observabilityv1.TraceBucket) bucketCounts {
	return bucketCounts{
		bucket.GetTraceCount(), bucket.GetErrorCount(), bucket.GetP50DurationNanos(), bucket.GetP95DurationNanos(),
	}
}

func TestTraceBuckets(t *testing.T) {
	f, summaries := newTraceSummaryFixture(t)
	base := &observabilityv1.QueryTraceBucketsRequest{
		Params: &observabilityv1.QueryTraceBucketsParams{
			StartTime:       summaries.GetParams().GetStartTime(),
			EndTime:         summaries.GetParams().GetEndTime(),
			IntervalSeconds: 1,
		},
		Scope: summaries.GetScope(),
	}
	empty := bucketCounts{}
	cart := bucketCounts{1, 1, uint64(4 * time.Second), uint64(4 * time.Second)}
	t.Run("total", func(t *testing.T) {
		result, err := f.client.QueryTraceBuckets(t.Context(), base, TraceFilter{})
		if err != nil {
			t.Fatal(err)
		}
		want := bucketCounts{3, 1, uint64(time.Second), uint64(3700 * time.Millisecond)}
		if got := countsOf(result.GetTotal()); got != want {
			t.Fatalf("total = %v, want %v", got, want)
		}
		req := proto.CloneOf(base)
		req.Scope.WorkspaceId = testUnknownWorkspaceID
		result, err = f.client.QueryTraceBuckets(t.Context(), req, TraceFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if got := countsOf(result.GetTotal()); got != (bucketCounts{}) {
			t.Fatalf("empty total = %v", got)
		}
	})
	for _, tc := range []struct {
		name   string
		query  string
		change func(*observabilityv1.QueryTraceBucketsRequest)
		want   []bucketCounts
	}{
		{"one second", "", func(*observabilityv1.QueryTraceBucketsRequest) {}, []bucketCounts{
			cart, {2, 0, uint64(time.Second), uint64(time.Second)}, empty, empty, empty, empty,
		}},
		{"percentiles", "", func(r *observabilityv1.QueryTraceBucketsRequest) {
			r.Params.IntervalSeconds = 5
		}, []bucketCounts{{3, 1, uint64(time.Second), uint64(3700 * time.Millisecond)}, empty}},
		{"unaligned start", "", func(r *observabilityv1.QueryTraceBucketsRequest) {
			r.Params.StartTime = timestamppb.New(r.GetParams().GetStartTime().AsTime().Add(1500 * time.Millisecond))
			r.Params.EndTime = timestamppb.New(r.GetParams().GetStartTime().AsTime().Add(time.Second))
			r.Params.IntervalSeconds = 2
		}, []bucketCounts{empty, empty}},
		{"status", "@status:ok", func(r *observabilityv1.QueryTraceBucketsRequest) {
			r.Params.IntervalSeconds = 5
		}, []bucketCounts{{2, 0, uint64(time.Second), uint64(time.Second)}, empty}},
		{"root name", "cart", func(r *observabilityv1.QueryTraceBucketsRequest) {
			r.Params.IntervalSeconds = 5
		}, []bucketCounts{{2, 1, uint64(2500 * time.Millisecond), uint64(3850 * time.Millisecond)}, empty}},
		{"minimum duration", "@duration:>=2000", func(*observabilityv1.QueryTraceBucketsRequest) {}, []bucketCounts{
			cart, empty, empty, empty, empty, empty,
		}},
		{"maximum duration", "@duration:<=2000", func(r *observabilityv1.QueryTraceBucketsRequest) {
			r.Params.IntervalSeconds = 5
		}, []bucketCounts{{2, 0, uint64(time.Second), uint64(time.Second)}, empty}},
		{"trace id", "@trace:" + fmt.Sprintf("%032x", 1), func(*observabilityv1.QueryTraceBucketsRequest) {}, []bucketCounts{
			cart, empty, empty, empty, empty, empty,
		}},
		{"attribute on any span", "-@user.id:42", func(r *observabilityv1.QueryTraceBucketsRequest) {
			r.Params.IntervalSeconds = 5
		}, []bucketCounts{{2, 0, uint64(time.Second), uint64(time.Second)}, empty}},
		{"resource scope", "", func(r *observabilityv1.QueryTraceBucketsRequest) {
			r.Scope = &observabilityv1.Scope{
				WorkspaceId:   testWorkspaceID,
				EnvironmentId: testEnvironmentID,
				ResourceIds:   []string{testWorkerResourceID},
			}
			r.Params.IntervalSeconds = 5
		}, []bucketCounts{{1, 1, uint64(3 * time.Second), uint64(3 * time.Second)}, empty}},
		{"workspace scope", "", func(r *observabilityv1.QueryTraceBucketsRequest) {
			r.Scope = &observabilityv1.Scope{WorkspaceId: testOtherWorkspaceID}
			r.Params.IntervalSeconds = 5
		}, []bucketCounts{{1, 0, uint64(time.Hour), uint64(time.Hour)}, empty}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := proto.CloneOf(base)
			tc.change(req)
			result, err := f.client.QueryTraceBuckets(t.Context(), req, traceFilter(t, tc.query))
			if err != nil {
				t.Fatal(err)
			}
			interval := time.Duration(req.GetParams().GetIntervalSeconds()) * time.Second
			got := make([]bucketCounts, 0, len(result.GetBuckets()))
			for i, bucket := range result.GetBuckets() {
				start := req.GetParams().GetStartTime().AsTime().Truncate(interval).Add(time.Duration(i) * interval)
				if !bucket.GetStartTime().AsTime().Equal(start) {
					t.Fatalf("bucket %d starts at %v, want %v", i, bucket.GetStartTime().AsTime(), start)
				}
				got = append(got, countsOf(bucket))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("buckets = %v, want %v", got, tc.want)
			}
		})
	}
}
