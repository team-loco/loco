package alerts

import "testing"

func TestFingerprintIgnoresLabelOrderAndSeparatesLabelSets(t *testing.T) {
	a := fingerprint(map[string]string{LabelName: "A", labelCluster: "x"})
	b := fingerprint(map[string]string{labelCluster: "x", LabelName: "A"})
	c := fingerprint(map[string]string{LabelName: "A", labelCluster: "xy"})
	d := fingerprint(map[string]string{LabelName: "Ax", labelCluster: "y"})
	if a != b {
		t.Errorf("same labels fingerprint %s and %s", a, b)
	}
	if a == c || c == d {
		t.Errorf("different label sets share a fingerprint: %s %s %s", a, c, d)
	}
}
