package ingest

import (
	"bytes"
	"errors"
	"math"
	"net/http"
	"slices"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func field(number protowire.Number, values ...[]byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, number, protowire.BytesType), slices.Concat(values...))
}

func fixed(number protowire.Number) []byte {
	return protowire.AppendFixed64(protowire.AppendTag(nil, number, protowire.Fixed64Type), 1)
}

func varint(number protowire.Number) []byte {
	return protowire.AppendVarint(protowire.AppendTag(nil, number, protowire.VarintType), 1)
}

func group(number protowire.Number, values ...[]byte) []byte {
	return slices.Concat(protowire.AppendTag(nil, number, protowire.StartGroupType), slices.Concat(values...),
		protowire.AppendTag(nil, number, protowire.EndGroupType))
}

// groupedLogs is a logs request inside a group.
func groupedLogs() []byte {
	return group(2, varint(1), field(1, field(2, bytes.Repeat(field(2), testElements))))
}

// decodedCost is the least a decoded message takes: its text and a fixed cost for each repeated element.
func decodedCost(message protoreflect.Message) int64 {
	var size int64
	value := func(descriptor protoreflect.FieldDescriptor, value protoreflect.Value) {
		switch descriptor.Kind() {
		case protoreflect.MessageKind:
			if isRecord(descriptor.Message()) {
				size += recordCost
			}
			size += decodedCost(value.Message())
		case protoreflect.StringKind:
			size += int64(len(value.String()))
		case protoreflect.BytesKind:
			size += int64(len(value.Bytes()))
		default:
		}
	}
	message.Range(func(descriptor protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if !descriptor.IsList() {
			value(descriptor, v)
			return true
		}
		for i := range v.List().Len() {
			size += elementCost
			value(descriptor, v.List().Get(i))
		}
		return true
	})
	return size
}

// FuzzTheCostCoversWhatIsDecoded checks that the encoded walk never counts less than the decoder produces.
func FuzzTheCostCoversWhatIsDecoded(f *testing.F) {
	empty := []byte{}
	attribute := field(1, field(1, []byte("k")), field(2, field(1, []byte("v"))))
	list := field(2, field(5, field(1), field(1, field(6, attribute)), field(1)))
	resource := field(1, attribute, attribute)
	record := field(2, fixed(1), field(5, list), field(6, list))
	for _, body := range [][]byte{
		empty,
		field(1, resource, field(2, field(1), record, record)),
		field(1, field(2, field(2)), resource, resource, field(3, []byte("url"))),
		field(1, resource, field(1000, field(1), record, record)),
		field(1, resource, field(99, resource), varint(98), group(97), field(2, record)),
		append(field(1, resource, field(2, record)), field(9, resource)...),
		field(1, resource, field(2, record))[:20],
		{0xff, 0xff},
		groupedLogs(),
	} {
		f.Add(byte(0), body)
		f.Add(byte(1), body)
	}
	exemplars := slices.Concat(field(8, fixed(2)), field(8, fixed(2)))
	packed, unpacked := field(6, make([]byte, 80)), bytes.Repeat(fixed(6), 10)
	varints := field(8, field(2, []byte{1, 0x80, 1, 3}), varint(2))
	points := slices.Concat(
		field(9, field(1, packed, exemplars), field(1, unpacked)),
		field(9, field(1, packed), field(1, unpacked)),
		field(10, field(1, varints, varints), field(1)),
		field(11, field(1, field(6), field(6, fixed(1)))),
		field(5, field(1), field(1)), field(7, field(1, field(7, field(1, []byte("a"))))),
	)
	f.Add(byte(2), field(1, resource, field(2, field(2, field(1, []byte("name")), points), field(2))))
	for number := protowire.Number(5); number <= 11; number++ {
		f.Add(byte(2), field(1, field(2, field(2, field(number, field(1, packed, unpacked, varints, exemplars))))))
	}
	f.Fuzz(func(t *testing.T, signal byte, body []byte) {
		var encoded []byte
		var message proto.Message
		var err error
		switch signal % 3 {
		case 0:
			request := plogotlp.NewExportRequest()
			if request.UnmarshalProto(body) != nil {
				return
			}
			message = &collogspb.ExportLogsServiceRequest{}
			encoded, err = request.MarshalProto()
		case 1:
			request := ptraceotlp.NewExportRequest()
			if request.UnmarshalProto(body) != nil {
				return
			}
			message = &coltracepb.ExportTraceServiceRequest{}
			encoded, err = request.MarshalProto()
		default:
			request := pmetricotlp.NewExportRequest()
			if request.UnmarshalProto(body) != nil {
				return
			}
			message = &colmetricspb.ExportMetricsServiceRequest{}
			encoded, err = request.MarshalProto()
		}
		if err != nil {
			t.Fatal(err)
		}
		_, size, _, err := limitRows(message.ProtoReflect().Descriptor(), body, math.MaxInt64)
		if err != nil {
			return
		}
		if err := proto.Unmarshal(encoded, message); err != nil {
			return
		}
		if want := decodedCost(message.ProtoReflect()); size.own < want {
			t.Errorf("own cost %d, want at least the %d of the decoded request", size.own, want)
		}
	})
}

func TestADeeplyNestedRequestIsRefusedWithoutARetry(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	for _, tc := range []struct {
		lists int
		want  int
	}{{10, http.StatusOK}, {maxDepth, http.StatusBadRequest}} {
		value := field(1, []byte("text"))
		for range tc.lists {
			value = field(5, field(1, value))
		}
		body := field(1, field(1, field(1, field(1, []byte("a")), field(2, value))))
		if response := post(t, service, cp.bearer(), protobufContentType, "", body); response.Code != tc.want {
			t.Errorf("%d nested lists: status %d, want %d", tc.lists, response.Code, tc.want)
		}
	}
	if len(recorder.received) != 0 {
		t.Fatalf("stored %d requests, want 0", len(recorder.received))
	}
}

func TestAGroupIsRefusedWithoutARetry(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	for _, body := range [][]byte{groupedLogs(), field(1, group(97))} {
		if _, _, _, err := limitRows(logsMessage(), body, math.MaxInt64); !errors.Is(err, errGroup) {
			t.Errorf("error %v, want %v", err, errGroup)
		}
		response := post(t, service, cp.bearer(), protobufContentType, "", body)
		if response.Code != http.StatusBadRequest {
			t.Errorf("status %d, want %d", response.Code, http.StatusBadRequest)
		}
	}
	if len(recorder.received) != 0 {
		t.Fatalf("stored %d requests, want 0", len(recorder.received))
	}
}

// TestARequestTheDecoderRefusesReturnsItsBudget sends a log time as a varint, which only the decoder refuses.
func TestARequestTheDecoderRefusesReturnsItsBudget(t *testing.T) {
	service, _, cp := newTestService(t, nil)
	body := field(1, field(2, field(2, varint(1))))
	if _, _, _, err := limitRows(logsMessage(), body, math.MaxInt64); err != nil {
		t.Fatalf("measure: %v", err)
	}
	response := post(t, service, cp.bearer(), protobufContentType, "", body)
	if response.Code != http.StatusBadRequest {
		t.Errorf("status %d, want %d", response.Code, http.StatusBadRequest)
	}
	requireIdle(t, service)
}

func TestAWorkspaceIsNamedAsTheDecoderReadsIt(t *testing.T) {
	workspace := func(id string) []byte {
		return field(1, field(1, []byte(workspaceAttribute)), field(2, field(1, []byte(id))))
	}
	other := field(1, field(1, []byte("a")), field(2, field(1, []byte("b"))))
	for _, resource := range [][]byte{
		slices.Concat(field(1, other), field(2)),
		field(1, other, workspace("one"), workspace("two")),
		slices.Concat(field(1, other), field(1, workspace("one"))),
		field(1, field(1, field(1, []byte("a")), field(1, []byte(workspaceAttribute)),
			field(2, field(1, []byte("one"))), field(2, field(1, []byte("two"))))),
		field(1, field(1, field(1, []byte(workspaceAttribute)), field(2, varint(2)))),
	} {
		request := plogotlp.NewExportRequest()
		if err := request.UnmarshalProto(field(1, resource)); err != nil {
			t.Fatal(err)
		}
		want := workspaceOf(request.Logs().ResourceLogs().At(0).Resource())
		if got := encodedWorkspace(resource); got != want {
			t.Errorf("workspace of %x = %q, want %q", resource, got, want)
		}
	}
	if err := eachField([]byte{0xff}, nil); err == nil || errors.Is(err, errTooDeep) {
		t.Errorf("a truncated field gives %v", err)
	}
}
