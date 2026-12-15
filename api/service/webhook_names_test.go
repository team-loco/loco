package service

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
)

const unknownRecordType = "build.faild"

// A webhook subscribes to record types by name, so an audit action and an event type that share
// a name would deliver the wrong kind of record.
func TestAuditActionsAndEventTypesDoNotShareNames(t *testing.T) {
	for _, action := range audit.Actions {
		if _, ok := events.Types[action]; ok {
			t.Errorf("%q is both an audit action and an event type", action)
		}
	}
}

func TestKnownRecordTypesAcceptsBothKinds(t *testing.T) {
	if !knownRecordTypes([]string{events.BuildFailed, audit.WebhookTest}) {
		t.Fatal("an event type and an audit action are both valid subscriptions")
	}
	if knownRecordTypes([]string{events.BuildFailed, unknownRecordType}) {
		t.Fatal("an unknown name must be rejected")
	}
}

func TestWebhookDocsListEveryRecordType(t *testing.T) {
	page, err := os.ReadFile("../../docs/content/operations/webhooks.md")
	if err != nil {
		t.Fatalf("read webhooks page: %v", err)
	}
	for _, name := range append(slices.Collect(maps.Keys(events.Types)), audit.Actions...) {
		if !strings.Contains(string(page), "`"+name+"`") {
			t.Errorf("docs/content/operations/webhooks.md does not list `%s`", name)
		}
	}
}
