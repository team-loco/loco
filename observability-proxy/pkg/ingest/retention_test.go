package ingest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"go.opentelemetry.io/collector/pdata/pcommon"

	ingestv1 "github.com/team-loco/loco/gen/go/loco/ingest/v1"
	"github.com/team-loco/loco/internal/ingesttoken/ingesttest"
)

const (
	testRetentionTTL   = 30 * time.Second
	testRetentionRetry = 5 * time.Second
)

func stampedDays(t *testing.T, resource pcommon.Resource) string {
	t.Helper()
	days, ok := resource.Attributes().Get(retentionAttribute)
	if !ok {
		t.Fatalf("resource %v has no %s", resource.Attributes().AsRaw(), retentionAttribute)
	}
	return days.Str()
}

func TestTenancyFilterStampsEachSignalsRetention(t *testing.T) {
	now := time.Now()
	cp := newPlacedControlPlane(t)
	cp.Update(func(state *ingesttest.State) {
		state.WorkspaceRetention[testWorkspaceID] = &ingestv1.Retention{LogDays: 3, TraceDays: 5, MetricDays: 9}
		state.Retention = &ingestv1.Retention{LogDays: 400, TraceDays: 500, MetricDays: 600}
	})
	admission, err := cp.gate().Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	filter := newTenancyFilter(t.Context(), admission)

	logs := testLogs(now)
	platform := logs.ResourceLogs().AppendEmpty()
	platform.Resource().Attributes().PutStr(retentionAttribute, "1")
	logs.ResourceLogs().At(0).ScopeLogs().CopyTo(platform.ScopeLogs())
	traces := testTraces(now)
	metrics := testMetrics(now)
	filter.logs(logs)
	filter.traces(traces)
	filter.metrics(metrics)
	if filter.err != nil || filter.rejected() != 0 {
		t.Fatalf("filter: %v, rejected %d", filter.err, filter.rejected())
	}

	for name, got := range map[string][2]string{
		"workspace logs":    {stampedDays(t, logs.ResourceLogs().At(0).Resource()), "3"},
		"cluster logs":      {stampedDays(t, logs.ResourceLogs().At(1).Resource()), "400"},
		"workspace traces":  {stampedDays(t, traces.ResourceSpans().At(0).Resource()), "5"},
		"workspace metrics": {stampedDays(t, metrics.ResourceMetrics().At(0).Resource()), "9"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s keep %s days, want %s", name, got[0], got[1])
		}
	}
	if calls := cp.RetentionCalls(); len(calls) != 1 || !slices.Equal(calls[0], []string{testWorkspaceID}) {
		t.Fatalf("retention calls = %v, want one for the placed workspace", calls)
	}
}

func TestTenancyFilterRejectsSummariesAndKeepsTheOtherMetrics(t *testing.T) {
	now := time.Now()
	cp := newPlacedControlPlane(t)
	admission, err := cp.gate().Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	filter := newTenancyFilter(t.Context(), admission)
	metrics := testMetrics(now)
	stored := metrics.DataPointCount()
	summary := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().AppendEmpty().SetEmptySummary()
	for range 2 {
		summary.DataPoints().AppendEmpty().SetTimestamp(pcommon.NewTimestampFromTime(now))
	}
	filter.metrics(metrics)
	if filter.err != nil || filter.rejected() != 2 || filter.counts[rejectSummary] != 2 {
		t.Fatalf("filter: %v, rejected %v, want 2 summaries", filter.err, filter.counts)
	}
	if got := metrics.DataPointCount(); got != stored {
		t.Fatalf("kept %d data points, want the other metrics' %d", got, stored)
	}
}

func TestTenancyFilterRejectsOnlyRecordsOfAWorkspaceWithoutRetention(t *testing.T) {
	for name, retention := range map[string]*ingestv1.Retention{
		"missing": nil,
		"zero":    {LogDays: 0, TraceDays: 1, MetricDays: 1},
	} {
		t.Run(name, func(t *testing.T) { requireOnlyUnretainedRejected(t, retention) })
	}
}

// requireOnlyUnretainedRejected filters one record of a workspace the control plane gives
// retention, nil for none, and one of a workspace with a valid retention.
func requireOnlyUnretainedRejected(t *testing.T, retention *ingestv1.Retention) {
	t.Helper()
	now := time.Now()
	cp := newPlacedControlPlane(t)
	cp.Place(testOtherWorkspaceID, now.Add(-testPlacedFor), time.Time{})
	cp.Update(func(state *ingesttest.State) {
		state.WorkspaceRetention[testWorkspaceID] = retention
		if retention == nil {
			delete(state.WorkspaceRetention, testWorkspaceID)
		}
	})
	admission, err := cp.gate().Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	filter := newTenancyFilter(t.Context(), admission)
	logs := testLogs(now)
	kept := logs.ResourceLogs().AppendEmpty()
	testLogs(now).ResourceLogs().At(0).CopyTo(kept)
	kept.Resource().Attributes().PutStr(workspaceAttribute, testOtherWorkspaceID)
	kept.Resource().Attributes().Remove(resourceAttribute)

	filter.logs(logs)

	if filter.err != nil || filter.counts[rejectNoRetention] != 1 || filter.rejected() != 1 {
		t.Fatalf("filter error %v, rejections %v, want one %s", filter.err, filter.counts, rejectNoRetention)
	}
	if logs.ResourceLogs().Len() != 1 || workspaceOf(logs.ResourceLogs().At(0).Resource()) != testOtherWorkspaceID {
		t.Fatalf("kept %v, want only the other workspace's resource", logs.ResourceLogs())
	}
	if days := stampedDays(t, logs.ResourceLogs().At(0).Resource()); days != "30" {
		t.Fatalf("kept resource keeps %s days, want 30", days)
	}
}

// countingFetch answers every ID with one day and records each call's IDs.
type countingFetch struct {
	mu      sync.Mutex
	calls   [][]string
	release chan struct{}
}

func (c *countingFetch) fetch(_ context.Context, ids []string) (map[string]*ingestv1.Retention, error) {
	c.mu.Lock()
	c.calls = append(c.calls, ids)
	c.mu.Unlock()
	if c.release != nil {
		<-c.release
	}
	days := make(map[string]*ingestv1.Retention, len(ids))
	for _, id := range ids {
		days[id] = &ingestv1.Retention{LogDays: 1, TraceDays: 1, MetricDays: 1}
	}
	return days, nil
}

func (c *countingFetch) recorded() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func TestRetentionCacheFetchesOnlyMissingOrStaleWorkspaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newRetentionCache(testRetentionTTL, testRetentionRetry)
		fetch := &countingFetch{}
		lookup := func(ids ...string) {
			t.Helper()
			got, err := cache.lookup(t.Context(), ids, fetch.fetch)
			if err != nil || len(got) != len(slices.Compact(slices.Sorted(slices.Values(ids)))) {
				t.Fatalf("lookup %v = %v, %v", ids, got, err)
			}
		}

		lookup("a", "b", "a")
		lookup("a", "b")
		time.Sleep(testRetentionTTL / 2)
		lookup("a", "b", "c")
		time.Sleep(testRetentionTTL / 2)
		lookup("a", "b", "c")

		want := [][]string{{"a", "b"}, {"c"}, {"a", "b"}}
		if got := fetch.recorded(); !slices.EqualFunc(got, want, slices.Equal) {
			t.Fatalf("fetches = %v, want %v", got, want)
		}
	})
}

func TestRetentionCacheSharesOneFetchAcrossConcurrentLookups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newRetentionCache(testRetentionTTL, testRetentionRetry)
		fetch := &countingFetch{release: make(chan struct{})}
		var lookups sync.WaitGroup
		for range 3 {
			lookups.Go(func() {
				if _, err := cache.lookup(t.Context(), []string{"a", "b"}, fetch.fetch); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		close(fetch.release)
		lookups.Wait()

		if got := fetch.recorded(); len(got) != 1 {
			t.Fatalf("fetches = %v, want one", got)
		}
	})
}

func TestRetentionCacheDoesNotKeepAFailedFetch(t *testing.T) {
	cache := newRetentionCache(testRetentionTTL, testRetentionRetry)
	failure := errors.New("control plane down")
	_, err := cache.lookup(
		t.Context(),
		[]string{"a"},
		func(context.Context, []string) (map[string]*ingestv1.Retention, error) {
			return nil, failure
		},
	)
	if !errors.Is(err, failure) {
		t.Fatalf("lookup = %v, want %v", err, failure)
	}
	fetch := &countingFetch{}
	if _, err = cache.lookup(t.Context(), []string{"a"}, fetch.fetch); err != nil || len(fetch.recorded()) != 1 {
		t.Fatalf("lookup after a failure = %v, fetches %v", err, fetch.recorded())
	}
}

func TestRetentionCacheUsesItsEntriesForAnHourOfOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newRetentionCache(testRetentionTTL, testRetentionRetry)
		if _, err := cache.lookup(t.Context(), []string{"a", "b"}, (&countingFetch{}).fetch); err != nil {
			t.Fatal(err)
		}
		calls := 0
		failure := connect.NewError(connect.CodeUnavailable, "down")
		lookup := func(ids ...string) error {
			got, err := cache.lookup(
				t.Context(),
				ids,
				func(context.Context, []string) (map[string]*ingestv1.Retention, error) {
					calls++
					return nil, failure
				},
			)
			if err == nil && len(got) != len(ids) {
				t.Fatalf("lookup %v = %v, want every ID", ids, got)
			}
			return err
		}

		time.Sleep(testRetentionTTL)
		for _, ids := range [][]string{{"a"}, {"a", "b"}} {
			if err := lookup(ids...); err != nil {
				t.Fatalf("lookup %v during the outage: %v", ids, err)
			}
		}
		if err := lookup("a", "never-seen"); !errors.Is(err, failure) {
			t.Fatalf("lookup of a workspace without an entry = %v, want %v", err, failure)
		}
		if calls != 1 {
			t.Fatalf("asked %d times within the retry interval, want once", calls)
		}

		time.Sleep(time.Hour - testRetentionTTL - time.Second)
		if err := lookup("a"); err != nil || calls != 2 {
			t.Fatalf("lookup within the hour = %v after %d calls, want the entry after 2", err, calls)
		}
		time.Sleep(time.Second)
		if err := lookup("a"); !errors.Is(err, failure) {
			t.Fatalf("lookup after an hour = %v, want %v", err, failure)
		}
	})
}

func TestRetentionCacheRefusesAStaleEntryWhenTheControlPlaneAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newRetentionCache(testRetentionTTL, testRetentionRetry)
		if _, err := cache.lookup(t.Context(), []string{"a"}, (&countingFetch{}).fetch); err != nil {
			t.Fatal(err)
		}
		time.Sleep(testRetentionTTL)
		denied := connect.NewError(connect.CodePermissionDenied, "removed")
		_, err := cache.lookup(t.Context(), []string{"a"},
			func(context.Context, []string) (map[string]*ingestv1.Retention, error) { return nil, denied })
		if !errors.Is(err, denied) {
			t.Fatalf("lookup = %v, want %v", err, denied)
		}
	})
}

func TestRetentionCacheLookupsUseTheirEntriesWhileOneAsksInAnOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newRetentionCache(testRetentionTTL, testRetentionRetry)
		if _, err := cache.lookup(t.Context(), []string{"a", "b"}, (&countingFetch{}).fetch); err != nil {
			t.Fatal(err)
		}
		down := connect.NewError(connect.CodeUnavailable, "down")
		release := make(chan struct{})
		calls := 0
		hanging := func(context.Context, []string) (map[string]*ingestv1.Retention, error) {
			calls++
			<-release
			return nil, down
		}
		time.Sleep(testRetentionTTL)
		if _, err := cache.lookup(t.Context(), []string{"a"},
			func(context.Context, []string) (map[string]*ingestv1.Retention, error) { return nil, down }); err != nil {
			t.Fatal(err)
		}
		time.Sleep(testRetentionRetry)

		var asking sync.WaitGroup
		asking.Go(func() {
			if _, err := cache.lookup(t.Context(), []string{"a"}, hanging); err != nil {
				t.Errorf("asking lookup: %v", err)
			}
		})
		synctest.Wait()
		for _, ids := range [][]string{{"a"}, {"b"}, {"a", "b"}} {
			if got, err := cache.lookup(t.Context(), ids, hanging); err != nil || len(got) != len(ids) {
				t.Fatalf("lookup %v during the hanging call = %v, %v", ids, got, err)
			}
		}
		if calls != 1 {
			t.Fatalf("%d calls, want only the hanging one", calls)
		}
		close(release)
		asking.Wait()
	})
}

func TestRetentionCacheDropsAnEntryTheControlPlaneLeavesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newRetentionCache(testRetentionTTL, testRetentionRetry)
		if _, err := cache.lookup(t.Context(), []string{"a"}, (&countingFetch{}).fetch); err != nil {
			t.Fatal(err)
		}
		time.Sleep(testRetentionTTL)
		answer := func(err error) fetchRetention {
			return func(context.Context, []string) (map[string]*ingestv1.Retention, error) { return nil, err }
		}
		if got, err := cache.lookup(t.Context(), []string{"a"}, answer(nil)); err != nil || len(got) != 0 {
			t.Fatalf("lookup of a deleted workspace = %v, %v, want none", got, err)
		}
		down := connect.NewError(connect.CodeUnavailable, "down")
		if got, err := cache.lookup(t.Context(), []string{"a"}, answer(down)); !errors.Is(err, down) {
			t.Fatalf("lookup of a deleted workspace during an outage = %v, %v, want %v", got, err, down)
		}
	})
}
