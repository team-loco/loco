package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDeclaredVolumesReportsNoneAsEmpty(t *testing.T) {
	for want, volumes := range map[string]map[string]struct{}{
		`[]`:          nil,
		`["/a","/b"]`: {"/b": {}, "/a": {}},
	} {
		if got, err := json.Marshal(declaredVolumes(volumes)); err != nil || string(got) != want {
			t.Errorf("volumes of %v = %s, %v, want %s", volumes, got, err, want)
		}
	}
}

func TestResultFitsTheTerminationMessage(t *testing.T) {
	const digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	const dataFolder = "/data"
	long := strings.Repeat("&", maxTerminationMessage/2)
	for name, tt := range map[string]struct{ cmd, want, volumes, wantVolumes []string }{
		"short CMD": {
			cmd: []string{"npm start && true"}, want: []string{"npm start && true"},
			volumes: []string{}, wantVolumes: []string{},
		},
		"CMD that escapes past the limit": {
			cmd: []string{long}, volumes: []string{dataFolder}, wantVolumes: []string{dataFolder},
		},
		"volumes that escape past the limit": {cmd: []string{"npm start"}, volumes: []string{dataFolder, long}},
	} {
		encoded, err := encodeResult(t.Context(), result{ImageDigest: digest, Cmd: tt.cmd, Volumes: tt.volumes})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(encoded) > maxTerminationMessage {
			t.Errorf("%s: message is %d bytes", name, len(encoded))
		}
		var got result
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.ImageDigest != digest || !slices.Equal(got.Cmd, tt.want) {
			t.Errorf("%s: result = %+v, want CMD %q", name, got, tt.want)
		}
		if (got.Volumes == nil) != (tt.wantVolumes == nil) || !slices.Equal(got.Volumes, tt.wantVolumes) {
			t.Errorf("%s: volumes = %#v, want %#v", name, got.Volumes, tt.wantVolumes)
		}
	}
}
