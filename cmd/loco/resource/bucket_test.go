package resource

import (
	"strings"
	"testing"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestWriteOutputsNamesTheHiddenOutput(t *testing.T) {
	var stdout, stderr strings.Builder
	outputs := []*resourcev1.ResourceOutput{{Key: "S3_BUCKET", Value: "uploads-1a2b3c4d"}, {Key: "TOKEN", Secret: true}}
	if err := writeOutputs(&stdout, &stderr, outputs, ""); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "S3_BUCKET=uploads-1a2b3c4d\nTOKEN=\n" {
		t.Errorf("stdout = %q", stdout.String())
	}
	if stderr.String() != "TOKEN is hidden; pass --reveal to print it.\n" {
		t.Errorf("stderr = %q, want the note to name TOKEN", stderr.String())
	}
}
