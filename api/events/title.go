package events

// Title is the dashboard's label for an event of type typ that names region; a type without a label shows itself.
func Title(typ, region string) string {
	l, ok := labels[typ]
	if !ok {
		return typ
	}
	if l.inRegion && region != "" {
		return l.name + " in " + region
	}
	return l.name
}

// label is the dashboard's name for an event type; inRegion appends the region the event names.
type label struct {
	name     string
	inRegion bool
}

var labels = map[string]label{
	ResourceDegraded:     {"Degraded", true},
	ResourceRecovered:    {"Recovered", true},
	ResourcePartial:      {"Moved to another partial", false},
	ResourceDeleted:      {"Deleted", false},
	DeploymentCreated:    {"Deploy created", false},
	DeploymentReady:      {"Deploy ready", true},
	DeploymentFailed:     {"Deploy failed", true},
	DeploymentCrashed:    {"Deploy crashed", true},
	DeploymentCanceled:   {"Deploy canceled", false},
	BuildCreated:         {"Build queued", false},
	BuildStarted:         {"Build started", false},
	BuildSucceeded:       {"Build succeeded", false},
	BuildFailed:          {"Build failed", false},
	BuildCanceled:        {"Build canceled", false},
	ClusterSilent:        {"Cluster silent", false},
	ClusterRecovered:     {"Cluster recovered", false},
	ClusterHealthChanged: {"Cluster health changed", false},
	JobRunFailed:         {"Job run failed", true},
	JobRunMissed:         {"Job run missed", true},
	AlertFiring:          {"Alert firing", false},
	AlertResolved:        {"Alert resolved", false},
}
