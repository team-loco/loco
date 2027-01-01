package clickhouse

import (
	"slices"
	"testing"
	"time"
)

func TestLastVolumeUsageReadsEachVolumesLastMeasurement(t *testing.T) {
	f := newQueryFixture(t)
	const mounted, detached, unmeasured, other = "vol-mounted", "vol-detached", "vol-unmeasured", "vol-other"
	now := time.Now().UTC().Truncate(time.Second)
	for _, sample := range []struct {
		workspace, volume, metric string
		age                       time.Duration
		value                     float64
		flags                     uint32
	}{
		{testWorkspaceID, mounted, volumeUsageMetric, 2 * time.Minute, 5, 0},
		{testWorkspaceID, mounted, volumeUsageMetric, time.Minute, 7, 0},
		{testWorkspaceID, mounted, volumeUsageMetric, 0, 0, noRecordedValueFlag},
		{testWorkspaceID, mounted, volumeCapacityMetric, time.Minute, 100, 0},
		{testWorkspaceID, detached, volumeUsageMetric, 50 * time.Hour, 1, 0},
		{testWorkspaceID, detached, volumeUsageMetric, 49 * time.Hour, 3, 0},
		{testWorkspaceID, detached, volumeCapacityMetric, 49 * time.Hour, 50, 0},
		{testWorkspaceID, unmeasured, volumeCapacityMetric, time.Minute, 50, 0},
		{testWorkspaceID, other, volumeUsageMetric, time.Minute, 1, 0},
		{testWorkspaceID, other, volumeCapacityMetric, time.Minute, 1, 0},
		{"another-workspace", mounted, volumeUsageMetric, 0, 99, 0},
	} {
		attributes := tenantAttributes(sample.workspace, testEnvironmentID, sample.volume)
		attributes[retentionAttributeKey] = "30"
		if err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value, Flags) VALUES (?, ?, ?, ?, ?)",
			attributes,
			sample.metric,
			now.Add(-sample.age),
			sample.value,
			sample.flags,
		); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.client.LastVolumeUsage(t.Context(), testWorkspaceID, testEnvironmentID,
		[]string{mounted, detached, unmeasured}, now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i].MeasuredAt = got[i].MeasuredAt.UTC()
	}
	want := []VolumeUsage{
		{ResourceID: mounted, UsedBytes: 7, CapacityBytes: 100, MeasuredAt: now.Add(-time.Minute)},
		{ResourceID: detached, UsedBytes: 3, CapacityBytes: 50, MeasuredAt: now.Add(-49 * time.Hour)},
	}
	if !slices.Equal(got, want) {
		t.Errorf("usage = %v, want %v", got, want)
	}
}
