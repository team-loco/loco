package cluster

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"

	"github.com/team-loco/loco/internal/capacitymetrics"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
)

const (
	exportWorkspace   = "a0000000-0000-4000-8000-000000000001"
	exportEnvironment = "e0000000-0000-4000-8000-000000000001"
	exportResource    = "b0000000-0000-4000-8000-000000000001"
	exportInit        = "init"
)

type exportedPoint struct {
	metric string
	labels map[string]string
	value  float64
	at     int64
}

func readyExport(t *testing.T, pods ...any) *Inspector {
	t.Helper()
	inspector := NewInspector(nil, "", "")
	inspector.capacity = &capacityWatch{ctx: t.Context(), ready: make(chan struct{}),
		nodes: newCapacityStore(), pods: newCapacityStore()}
	if err := inspector.capacity.pods.Replace(pods, "1"); err != nil {
		t.Fatal(err)
	}
	close(inspector.capacity.ready)
	return inspector
}

func scrape(t *testing.T, handler http.Handler) []exportedPoint {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, capacitymetrics.Path, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body)
	}
	var points []exportedPoint
	for line := range strings.SplitSeq(strings.TrimSpace(response.Body.String()), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		open, closing := strings.IndexByte(line, '{'), strings.LastIndexByte(line, '}')
		fields := strings.Fields(line[closing+1:])
		value, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			t.Fatal(err)
		}
		at, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		labels := map[string]string{}
		for pair := range strings.SplitSeq(line[open+1:closing], `",`) {
			key, quoted, _ := strings.Cut(pair, "=")
			labels[key] = strings.Trim(quoted, `"`)
		}
		points = append(points, exportedPoint{metric: line[:open], labels: labels, value: value, at: at})
	}
	return points
}

func exportedPod(t *testing.T, points []exportedPoint, metric, name string) exportedPoint {
	t.Helper()
	for _, point := range points {
		if point.metric == metric && point.labels[capacitymetrics.Pod] == name {
			return point
		}
	}
	t.Fatalf("%s for %s not exported: %+v", metric, name, points)
	return exportedPoint{}
}

func membership(t *testing.T, points []exportedPoint) exportedPoint {
	t.Helper()
	for _, point := range points {
		if point.metric == capacitymetrics.Pods {
			return point
		}
	}
	t.Fatal("collection has no membership count")
	return exportedPoint{}
}

func TestCapacityMetricsExportOneCompleteCollection(t *testing.T) {
	t.Parallel()
	workload := pod("runtime", corev1.PodRunning, "200m", "128Mi")
	workload.UID = "runtime-uid"
	workload.Labels = map[string]string{
		locolabels.LabelManagedBy:     locolabels.ControllerManagedBy,
		locolabels.LabelWorkspaceID:   exportWorkspace,
		locolabels.LabelEnvironmentID: exportEnvironment,
		locolabels.LabelResourceID:    exportResource,
	}
	workload.Spec.InitContainers = []corev1.Container{{Name: exportInit, Resources: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("800m"), corev1.ResourceMemory: resource.MustParse("256Mi"),
		},
	}}}
	workload.Spec.Overhead = corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi"),
	}
	build := pod("build", corev1.PodPending, "1", "1Gi")
	// A standalone build keeps the identities its labels carry, even when they are not UUIDs.
	build.Labels = map[string]string{
		locolabels.LabelManagedBy:     locolabels.ControllerManagedBy,
		locolabels.LabelWorkspaceID:   "standalone-workspace",
		locolabels.LabelEnvironmentID: exportEnvironment,
		locolabels.LabelBuildID:       "standalone-build",
	}
	system := pod("system", corev1.PodRunning, "50m", "32Mi")
	system.Labels = map[string]string{locolabels.LabelWorkspaceID: "unmanaged-label"}
	finished := pod("finished", corev1.PodSucceeded, "1", "1Gi")
	unscheduled := pod("unscheduled", corev1.PodPending, "1", "1Gi")
	unscheduled.Spec.NodeName = ""
	inspector := readyExport(t, workload, build, system, finished, unscheduled)

	points := scrape(t, inspector.CapacityMetrics())
	cpu := exportedPod(t, points, capacitymetrics.CPU, "runtime")
	memory := exportedPod(t, points, capacitymetrics.Memory, "runtime")
	if cpu.value != 0.9 || memory.value != 335544320 {
		t.Fatalf("effective requests: cpu=%v memory=%v", cpu.value, memory.value)
	}
	if cpu.labels[capacitymetrics.PodUID] != "runtime-uid" || cpu.labels[capacitymetrics.Node] != "a" {
		t.Fatalf("pod identity: %v", cpu.labels)
	}
	if cpu.labels[capacitymetrics.Environment] != exportEnvironment {
		t.Fatalf("runtime environment: %v", cpu.labels)
	}
	buildCPU := exportedPod(t, points, capacitymetrics.CPU, "build")
	if buildCPU.labels[capacitymetrics.Workspace] != "standalone-workspace" {
		t.Fatalf("build workspace: %v", buildCPU.labels)
	}
	if buildCPU.labels[capacitymetrics.Environment] != "" ||
		buildCPU.labels[capacitymetrics.Build] != "standalone-build" {
		t.Fatalf("build attributed to an environment: %v", buildCPU.labels)
	}
	if exportedPod(t, points, capacitymetrics.CPU, "system").labels[capacitymetrics.Workspace] != "" {
		t.Fatal("an unmanaged pod was attributed to a workspace")
	}
	count := membership(t, points)
	if count.value != 3 {
		t.Fatalf("membership=%v", count.value)
	}
	for _, point := range points {
		if point.at != count.at || point.labels[capacitymetrics.Source] != count.labels[capacitymetrics.Source] {
			t.Fatalf("collection mixes timestamps or sources: %+v", point)
		}
	}
	report, err := inspector.Capacity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.GetCpuMillicoresRequested() != 900+1000+50 {
		t.Fatalf("heartbeat total and export disagree: %v", report)
	}
}

func TestCapacityMetricsDropDeletedPodsFromTheNextCollection(t *testing.T) {
	t.Parallel()
	kept := pod("kept", corev1.PodRunning, "100m", "64Mi")
	kept.UID = "kept"
	deleted := pod("deleted", corev1.PodRunning, "100m", "64Mi")
	deleted.UID = "deleted"
	inspector := readyExport(t, kept, deleted)
	handler := inspector.CapacityMetrics()
	first := membership(t, scrape(t, handler))
	if err := inspector.capacity.pods.Delete(deleted); err != nil {
		t.Fatal(err)
	}
	points := scrape(t, handler)
	second := membership(t, points)
	if second.value != 1 || len(points) != 3 {
		t.Fatalf("deleted pod remained: %+v", points)
	}
	if second.at <= first.at {
		t.Fatalf("collections share a timestamp: %d then %d", first.at, second.at)
	}
}

func TestCapacityMetricsRefuseAnUnsyncedWatch(t *testing.T) {
	t.Parallel()
	inspector := NewInspector(nil, "", "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	inspector.capacity = &capacityWatch{ctx: ctx, ready: make(chan struct{}),
		nodes: newCapacityStore(), pods: newCapacityStore()}
	response := httptest.NewRecorder()
	inspector.CapacityMetrics().ServeHTTP(
		response,
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, capacitymetrics.Path, nil),
	)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("an unsynced watch published a collection: %d %s", response.Code, response.Body)
	}
}

func BenchmarkCapacityMetrics(b *testing.B) {
	for _, count := range []int{1000, 100000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			runtime.GC()
			var baseline runtime.MemStats
			runtime.ReadMemStats(&baseline)
			store := newCapacityStore()
			for n := range count {
				p := pod(fmt.Sprintf("web-%08d-abcde", n), corev1.PodRunning, "500m", "128Mi")
				p.UID = types.UID(fmt.Sprintf("00000000-0000-4000-8000-%012d", n))
				p.Namespace = fmt.Sprintf("loco-ws-%08d", n%5000)
				p.Spec.NodeName = fmt.Sprintf("worker-%05d", n%2000)
				p.Labels = map[string]string{
					locolabels.LabelManagedBy:      locolabels.ControllerManagedBy,
					locolabels.LabelOrganizationID: exportWorkspace,
					locolabels.LabelWorkspaceID:    fmt.Sprintf("a0000000-0000-4000-8000-%012d", n%5000),
					locolabels.LabelEnvironmentID:  exportEnvironment,
					locolabels.LabelResourceID:     fmt.Sprintf("b0000000-0000-4000-8000-%012d", n%20000),
				}
				if err := store.Add(p); err != nil {
					b.Fatal(err)
				}
			}
			runtime.GC()
			var retained runtime.MemStats
			runtime.ReadMemStats(&retained)
			inspector := NewInspector(nil, "", "")
			inspector.capacity = &capacityWatch{
				ctx: b.Context(), nodes: newCapacityStore(), pods: store, ready: make(chan struct{}),
			}
			close(inspector.capacity.ready)
			handler := inspector.CapacityMetrics()
			b.ReportAllocs()
			b.ResetTimer()
			request := httptest.NewRequestWithContext(b.Context(), http.MethodGet, capacitymetrics.Path, nil)
			response := &discardResponse{header: http.Header{}}
			for b.Loop() {
				response.bytes = 0
				handler.ServeHTTP(response, request)
			}
			b.ReportMetric(float64(response.bytes), "response-bytes")
			b.ReportMetric(float64(int64(retained.HeapAlloc)-int64(baseline.HeapAlloc)), "retained-bytes")
		})
	}
}

// discardResponse counts a streamed response without buffering it, as the collector reads it.
type discardResponse struct {
	header http.Header
	bytes  int
}

func (w *discardResponse) Header() http.Header         { return w.header }
func (*discardResponse) WriteHeader(int)               {}
func (w *discardResponse) Write(p []byte) (int, error) { w.bytes += len(p); return len(p), nil }
