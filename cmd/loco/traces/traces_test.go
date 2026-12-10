package traces

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func summary(id string, start time.Time) *observabilityv1.TraceSummary {
	return &observabilityv1.TraceSummary{TraceId: id, RootSpanName: id, StartTime: timestamppb.New(start)}
}

func TestFollowPrintsSettledTracesOnceOldestFirst(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	p := &tracePrinter{out: &out, json: true, names: cmdutil.Target{}.ResourceNames(nil)}
	f := &follower{latest: now.Add(-time.Minute), seen: map[string]time.Time{}}

	batch := []*observabilityv1.TraceSummary{
		summary("late", now.Add(-6*time.Second)),
		summary("early", now.Add(-20*time.Second)),
		summary("unsettled", now.Add(-time.Second)),
	}
	if err := f.print(t.Context(), p, batch, now); err != nil {
		t.Fatal(err)
	}
	if err := f.print(t.Context(), p, batch, now.Add(settleDelay)); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for line := range strings.Lines(out.String()) {
		ids = append(ids, strings.Split(strings.Split(line, `"traceId":"`)[1], `"`)[0])
	}
	if got, want := strings.Join(ids, " "), "early late unsettled"; got != want {
		t.Fatalf("printed %q, want %q", got, want)
	}
}
