package ingest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/internal/ingesttoken/ingesttest"

	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	spb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
)

const (
	testMaxRequestBytes = 1 << 16
	testLogBody         = "hello"
)

var errStorageDown = errors.New("clickhouse: connection refused")

type recordingLogs struct {
	err      error
	received []plog.Logs
}

func (r *recordingLogs) consume(_ context.Context, logs plog.Logs) error {
	r.received = append(r.received, logs)
	return r.err
}

func newTestService(t *testing.T, logsErr error) (*Service, *recordingLogs, *controlPlane) {
	t.Helper()
	recorder := &recordingLogs{err: logsErr}
	logs, err := consumer.NewLogs(recorder.consume)
	if err != nil {
		t.Fatalf("logs consumer: %v", err)
	}
	traces, err := consumer.NewTraces(func(context.Context, ptrace.Traces) error { return nil })
	if err != nil {
		t.Fatalf("traces consumer: %v", err)
	}
	metrics, err := consumer.NewMetrics(func(context.Context, pmetric.Metrics) error { return nil })
	if err != nil {
		t.Fatalf("metrics consumer: %v", err)
	}
	cp := newPlacedControlPlane(t)
	service := newGatedService(Consumers{Logs: logs, Traces: traces, Metrics: metrics}, cp)
	return service, recorder, cp
}

func testLogsRequest() plogotlp.ExportRequest {
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	resourceLogs.Resource().Attributes().PutStr(workspaceAttribute, testWorkspaceID)
	record := resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	record.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	record.Body().SetStr(testLogBody)
	return plogotlp.NewExportRequestFromLogs(logs)
}

func protoBody(t *testing.T) []byte {
	t.Helper()
	request := testLogsRequest()
	body, err := request.MarshalProto()
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return body
}

func post(
	t *testing.T,
	service *Service,
	authorization, contentType, encoding string,
	body []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, LogsPath, bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	if authorization != "" {
		request.Header.Set(authorizationHeader, authorization)
	}
	if encoding != "" {
		request.Header.Set("Content-Encoding", encoding)
	}
	response := httptest.NewRecorder()
	service.Handler().ServeHTTP(response, request)
	return response
}

func decodeStatus(t *testing.T, response *httptest.ResponseRecorder) *spb.Status {
	t.Helper()
	if got := response.Header().Get("Content-Type"); got != protobufContentType {
		t.Fatalf("content type = %q, want %q", got, protobufContentType)
	}
	message := &spb.Status{}
	if err := proto.Unmarshal(response.Body.Bytes(), message); err != nil {
		t.Fatalf("decode status body %q: %v", response.Body.Bytes(), err)
	}
	return message
}

func gzipped(t *testing.T, body []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(body); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return compressed.Bytes()
}

// protoBodyOfSize encodes one log record in exactly size bytes, for a size near testMaxRequestBytes.
func protoBodyOfSize(t *testing.T, size int) []byte {
	t.Helper()
	request := testLogsRequest()
	record := request.Logs().ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	var body []byte
	for text := size / 2; len(body) != size; text += size - len(body) {
		record.Body().SetStr(strings.Repeat("x", text))
		var err error
		if body, err = request.MarshalProto(); err != nil {
			t.Fatalf("marshal request: %v", err)
		}
	}
	return body
}

func TestHTTPExportAcceptsABodyAtTheLimit(t *testing.T) {
	for _, encoding := range []string{"", gzipEncoding} {
		t.Run("encoding "+encoding, func(t *testing.T) {
			service, recorder, cp := newTestService(t, nil)
			body := protoBodyOfSize(t, testMaxRequestBytes)
			if encoding == gzipEncoding {
				body = gzipped(t, body)
			}
			response := post(t, service, cp.bearer(), protobufContentType, encoding, body)
			if response.Code != http.StatusOK || len(recorder.received) != 1 {
				t.Fatalf("status = %d with %d requests stored, want 200 with 1", response.Code, len(recorder.received))
			}
		})
	}
}

func TestHTTPExportAcceptsProtobufAndGzip(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	for _, test := range []struct {
		name        string
		contentType string
		encoding    string
		body        []byte
	}{
		{name: "protobuf", contentType: protobufContentType, body: protoBody(t)},
		{name: "content type parameter", contentType: protobufContentType + "; charset=utf-8", body: protoBody(t)},
		{name: "gzip", contentType: protobufContentType, encoding: gzipEncoding, body: gzipped(t, protoBody(t))},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := post(t, service, cp.bearer(), test.contentType, test.encoding, test.body)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, body %q", response.Code, response.Body.String())
			}
			if got := response.Header().Get("Content-Type"); got != protobufContentType {
				t.Fatalf("content type = %q, want %q", got, protobufContentType)
			}
		})
	}
	if len(recorder.received) != 3 {
		t.Fatalf("consumer received %d requests, want 3", len(recorder.received))
	}
	for _, logs := range recorder.received {
		body := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Str()
		if body != testLogBody {
			t.Fatalf("body = %q, want %q", body, testLogBody)
		}
	}
}

func TestHTTPExportStatusCodes(t *testing.T) {
	request := testLogsRequest()
	jsonBody, err := request.MarshalJSON()
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	for _, test := range []struct {
		name        string
		consumerErr error
		contentType string
		encoding    string
		body        []byte
		wantHTTP    int
		wantCode    codes.Code
	}{
		{
			name: "storage unavailable is retryable", consumerErr: errStorageDown,
			contentType: protobufContentType, wantHTTP: http.StatusServiceUnavailable, wantCode: codes.Unavailable,
		},
		{
			name: "permanent consumer error is not retryable", consumerErr: consumererror.NewPermanent(errStorageDown),
			contentType: protobufContentType, wantHTTP: http.StatusBadRequest, wantCode: codes.InvalidArgument,
		},
		{
			name: "undecodable body", contentType: protobufContentType, body: []byte{0xff, 0xff},
			wantHTTP: http.StatusBadRequest, wantCode: codes.InvalidArgument,
		},
		{
			name: "json is unsupported", contentType: "application/json", body: jsonBody,
			wantHTTP: http.StatusUnsupportedMediaType, wantCode: codes.InvalidArgument,
		},
		{
			name: "unsupported content type", contentType: "text/plain",
			wantHTTP: http.StatusUnsupportedMediaType, wantCode: codes.InvalidArgument,
		},
		{
			name: "unsupported encoding", contentType: protobufContentType, encoding: "br",
			wantHTTP: http.StatusBadRequest, wantCode: codes.InvalidArgument,
		},
		{
			name: "oversized body", contentType: protobufContentType, body: protoBodyOfSize(t, testMaxRequestBytes+1),
			wantHTTP: http.StatusRequestEntityTooLarge, wantCode: codes.InvalidArgument,
		},
		{
			name: "gzip expands past the limit", contentType: protobufContentType, encoding: gzipEncoding,
			body:     gzipped(t, protoBodyOfSize(t, testMaxRequestBytes+1)),
			wantHTTP: http.StatusRequestEntityTooLarge, wantCode: codes.InvalidArgument,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, _, cp := newTestService(t, test.consumerErr)
			body := test.body
			if body == nil {
				body = protoBody(t)
			}
			response := post(t, service, cp.bearer(), test.contentType, test.encoding, body)
			if response.Code != test.wantHTTP {
				t.Fatalf("status = %d, want %d", response.Code, test.wantHTTP)
			}
			message := decodeStatus(t, response)
			if codes.Code(message.GetCode()) != test.wantCode {
				t.Fatalf("status code = %s, want %s", codes.Code(message.GetCode()), test.wantCode)
			}
			if bytes.Contains(response.Body.Bytes(), []byte(errStorageDown.Error())) {
				t.Fatalf("response exposes the storage error: %q", response.Body.String())
			}
		})
	}
}

func TestHTTPExportRejectsOtherMethods(t *testing.T) {
	service, _, _ := newTestService(t, nil)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, LogsPath, nil)
	response := httptest.NewRecorder()
	service.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
}

func TestIngestFailuresStayDiagnosticWithoutFeedingBack(t *testing.T) {
	for _, failure := range []struct {
		name string
		auth bool
	}{{name: "storage"}, {name: "auth", auth: true}} {
		t.Run(failure.name, func(t *testing.T) {
			service, recorder, cp := newTestService(t, errStorageDown)
			diagnostic := errStorageDown.Error()
			if failure.auth {
				cp.Update(func(state *ingesttest.State) { state.Outage = true })
				diagnostic = ErrAuthUnavailable.Error()
			}
			var output bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			response := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t))
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("failure status=%d", response.Code)
			}
			if failure.auth && len(recorder.received) != 0 {
				t.Fatal("auth outage reached storage instead of testing the pre-admission boundary")
			}
			var record map[string]any
			if err := json.Unmarshal(output.Bytes(), &record); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(fmt.Sprint(record["error"]), diagnostic) {
				t.Fatalf("actual failure was hidden: %s", &output)
			}
			if record[feedbackLogAttribute] != true {
				t.Fatalf("ingest failure can feed back: %s", &output)
			}
		})
	}
}

func TestRetryWaitVariesWithinItsBounds(t *testing.T) {
	for _, longest := range []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, testRetryAfter} {
		service := &Service{retryAfter: longest}
		waits := map[time.Duration]bool{}
		for range 1000 {
			wait := service.retryWait()
			if wait < longest/2 || wait > longest || wait%time.Second != 0 {
				t.Fatalf("wait = %s, want whole seconds from %s to %s", wait, longest/2, longest)
			}
			waits[wait] = true
		}
		if longest == testRetryAfter && len(waits) == 1 {
			t.Fatalf("every wait is the same: %v", waits)
		}
	}
}

func TestABodyThatArrivesTooSlowlyIsRetried(t *testing.T) {
	service, _, cp := newTestService(t, nil)
	service.bodyTimeout = 10 * time.Millisecond
	server := httptest.NewServer(service.Handler())
	defer server.Close()
	for _, encoding := range []string{"identity", gzipEncoding} {
		t.Run(encoding, func(t *testing.T) {
			connection, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			if err = connection.SetDeadline(time.Now().Add(testWaitLimit)); err != nil {
				t.Fatal(err)
			}
			header := "POST " + LogsPath + " HTTP/1.1\r\nHost: loco\r\nContent-Length: 1000\r\n" +
				"Content-Type: " + protobufContentType + "\r\nAuthorization: " + cp.bearer() + "\r\n"
			if encoding == gzipEncoding {
				header += "Content-Encoding: gzip\r\n"
			}
			if _, err = io.WriteString(connection, header+"\r\n\x1f\x8b"); err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(bufio.NewReader(connection), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") == "" {
				t.Errorf("status %d, headers %v, want a retry", response.StatusCode, response.Header)
			}
		})
	}
}
