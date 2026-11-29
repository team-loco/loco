package cluster

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/team-loco/loco/internal/capacitymetrics"
)

var reservationLabels = []string{capacitymetrics.Source, capacitymetrics.Node, capacitymetrics.PodUID,
	capacitymetrics.Pod, capacitymetrics.Namespace, capacitymetrics.Organization, capacitymetrics.Workspace,
	capacitymetrics.Environment, capacitymetrics.Resource, capacitymetrics.Build}

// CapacityMetrics serves every assigned, non-terminal pod's reservation from the capacity
// watch for the cluster collector to scrape. Each response is one complete collection: its
// points share a timestamp, and the membership count closes it, so a deleted pod is absent
// from the next collection.
func (i *Inspector) CapacityMetrics() http.Handler {
	source := uuid.NewString()
	var mu sync.Mutex
	var previous time.Time
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := i.capacityReady(r.Context()); err != nil {
			http.Error(w, "capacity watch is not ready", http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		// Timestamps stay unique within this source, so collections never merge.
		at := time.Now().UTC().Truncate(time.Millisecond)
		if !at.After(previous) {
			at = previous.Add(time.Millisecond)
		}
		previous = at
		mu.Unlock()
		reservations := i.capacity.pods.reservations()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		out := bufio.NewWriter(w)
		if err := writeReservations(out, source, at, reservations); err != nil {
			slog.DebugContext(r.Context(), "write capacity metrics", "error", err)
			return
		}
		if err := out.Flush(); err != nil {
			slog.DebugContext(r.Context(), "write capacity metrics", "error", err)
		}
	})
}

func (i *Inspector) capacityReady(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if i.capacity == nil {
		return errCapacityNotReady
	}
	if err := context.Cause(i.capacity.ctx); err != nil {
		return err
	}
	select {
	case <-i.capacity.ready:
		return nil
	default:
		return errCapacityNotReady
	}
}

func writeReservations(out io.Writer, source string, at time.Time, reservations []exportedReservation) error {
	for _, name := range []string{capacitymetrics.CPU, capacitymetrics.Memory, capacitymetrics.Pods} {
		if _, err := fmt.Fprintf(out, "# TYPE %s gauge\n", name); err != nil {
			return err
		}
	}
	millis := at.UnixMilli()
	// One reused buffer per collection keeps the export from allocating per pod.
	var labels, line []byte
	for _, reservation := range reservations {
		pod := reservation.pod
		labels = labels[:0]
		for index, value := range []string{source, pod.node, string(reservation.uid), pod.name, pod.namespace,
			pod.organization, pod.workspace, pod.environment, pod.resource, pod.build} {
			if index > 0 {
				labels = append(labels, ',')
			}
			labels = append(labels, reservationLabels[index]...)
			labels = append(labels, '=')
			labels = strconv.AppendQuote(labels, value)
		}
		line = appendPoint(
			line[:0],
			capacitymetrics.CPU,
			labels,
			strconv.FormatFloat(float64(reservation.cpu)/1000, 'g', -1, 64),
			millis,
		)
		line = appendPoint(line, capacitymetrics.Memory, labels, strconv.FormatInt(reservation.memory, 10), millis)
		if _, err := out.Write(line); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(out, "%s{%s=%q} %d %d\n",
		capacitymetrics.Pods, capacitymetrics.Source, source, len(reservations), millis)
	return err
}

func appendPoint(line []byte, metric string, labels []byte, value string, millis int64) []byte {
	line = append(line, metric...)
	line = append(line, '{')
	line = append(line, labels...)
	line = append(line, "} "...)
	line = append(line, value...)
	line = append(line, ' ')
	line = strconv.AppendInt(line, millis, 10)
	return append(line, '\n')
}
