package follow

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"slices"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"

	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

func TestCursorSurvivesItsToken(t *testing.T) {
	t.Parallel()
	for _, want := range []Cursor{
		{timeline: 1},
		{timeline: 3, floor: 41, seen: []int64{42, 90, 1 << 40}},
	} {
		got, err := Decode(want.Encode())
		if err != nil {
			t.Fatal(err)
		}
		if got.timeline != want.timeline || got.floor != want.floor || !slices.Equal(got.seen, want.seen) {
			t.Errorf("decoded %+v, want %+v", got, want)
		}
	}
}

func TestDecodeRejectsAMalformedToken(t *testing.T) {
	t.Parallel()
	token := func(values ...uint64) string {
		var raw []byte
		for _, value := range values {
			raw = binary.AppendUvarint(raw, value)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	for name, raw := range map[string]string{
		"not base64":         "?",
		"no floor":           token(1),
		"negative floor":     token(1, 1<<63),
		"repeated seq":       token(1, 5, 0),
		"seq past the range": token(1, 5, 1<<63-1),
		"too many seqs":      token(append([]uint64{1, 5}, slices.Repeat([]uint64{1}, maxSeen+1)...)...),
		"cut number":         base64.RawURLEncoding.EncodeToString([]byte{1, 5, 0x80}),
	} {
		if _, err := Decode(raw); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("%s: error = %v, want ErrInvalidCursor", name, err)
		}
	}
}

func TestACursorMovesToTheSettledRowsOnlyOnceTheClientHasThemAll(t *testing.T) {
	t.Parallel()
	c := Cursor{}.advance(found{settled: 3, seqs: []int64{1, 2, 3}}, 2)
	if c.floor != 0 || !slices.Equal(c.seen, []int64{1, 2}) {
		t.Fatalf("cursor after a page with more to come = %+v, want floor 0", c)
	}
	c = c.advance(found{settled: 3, seqs: []int64{3, 5}}, 1)
	if c.floor != 0 || !slices.Equal(c.seen, []int64{1, 2, 3}) {
		t.Fatalf("cursor of a client that left a row = %+v, want floor 0", c)
	}
	c = c.advance(found{settled: 3, seqs: []int64{5}}, 9)
	if c.floor != 3 || !slices.Equal(c.seen, []int64{5}) {
		t.Fatalf("cursor of a client that has every row = %+v, want 5 above floor 3", c)
	}
}

func TestAFullCursorKeepsItsNewestSeqs(t *testing.T) {
	t.Parallel()
	c := Cursor{}
	for seq := int64(1); seq <= maxSeen; seq++ {
		c.seen = append(c.seen, seq)
	}
	c = c.advance(found{seqs: []int64{maxSeen + 1, maxSeen + 2}}, 10)
	if c.floor != 2 || len(c.seen) != maxSeen || c.seen[maxSeen-1] != maxSeen+2 {
		t.Fatalf("cursor holds %d seqs above %d, want the newest %d above 2", len(c.seen), c.floor, maxSeen)
	}
}

func TestAFullCursorFitsTheRequestField(t *testing.T) {
	t.Parallel()
	// The widest gaps five bytes hold: 2^35 rows between two of the scope's.
	c := Cursor{timeline: 1 << 31, floor: 1}
	for i := range int64(maxSeen) {
		c.seen = append(c.seen, 1+(i+1)*(1<<35-1))
	}
	cursor := c.Encode()
	if err := protovalidate.Validate(&eventv1.ListEventsRequest{
		OrgId: uuid.NewString(), FollowCursor: cursor,
	}); err != nil {
		t.Fatalf("a cursor of %d bytes: %v", len(cursor), err)
	}
	if _, err := Decode(cursor); err != nil {
		t.Fatal(err)
	}
}
