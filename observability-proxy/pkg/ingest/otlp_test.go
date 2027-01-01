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
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	spb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
)

const (
	testMaxRequestBytes = 1 << 16
	testBufferBytes     = 1 << 20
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

func TestHTTPExportAcceptsProtobufAndGzip(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(protoBody(t)); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	for _, test := range []struct {
		name        string
		contentType string
		encoding    string
		body        []byte
	}{
		{name: "protobuf", contentType: protobufContentType, body: protoBody(t)},
		{name: "content type parameter", contentType: protobufContentType + "; charset=utf-8", body: protoBody(t)},
		{name: "gzip", contentType: protobufContentType, encoding: gzipEncoding, body: compressed.Bytes()},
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
			name: "oversized body", contentType: protobufContentType, body: make([]byte, testMaxRequestBytes+1),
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

func grpcClient(t *testing.T, service *Service) plogotlp.GRPCClient {
	t.Helper()
	listener := bufconn.Listen(testBufferBytes)
	server := service.GRPCServer()
	go func() {
		if err := server.Serve(listener); err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	t.Cleanup(server.Stop)
	dial := func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }
	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(dial),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close conn: %v", err)
		}
	})
	return plogotlp.NewGRPCClient(conn)
}

func grpcAuthorized(t *testing.T, cp *controlPlane) context.Context {
	t.Helper()
	return metadata.AppendToOutgoingContext(t.Context(), authorizationMetadata, cp.bearer())
}

func TestGRPCExportStatusCodes(t *testing.T) {
	for _, test := range []struct {
		name        string
		consumerErr error
		want        codes.Code
	}{
		{name: "accepted", want: codes.OK},
		{name: "storage unavailable is retryable", consumerErr: errStorageDown, want: codes.Unavailable},
		{
			name: "permanent consumer error is not retryable", consumerErr: consumererror.NewPermanent(errStorageDown),
			want: codes.InvalidArgument,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, recorder, cp := newTestService(t, test.consumerErr)
			client := grpcClient(t, service)
			_, err := client.Export(grpcAuthorized(t, cp), testLogsRequest())
			if got := status.Code(err); got != test.want {
				t.Fatalf("code = %s, want %s (%v)", got, test.want, err)
			}
			if len(recorder.received) != 1 {
				t.Fatalf("consumer received %d requests, want 1", len(recorder.received))
			}
			if err != nil && strings.Contains(err.Error(), errStorageDown.Error()) {
				t.Fatalf("error exposes the storage error: %v", err)
			}
		})
	}
}

func TestGRPCRejectsOversizedMessages(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	client := grpcClient(t, service)
	logs := plog.NewLogs()
	record := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	oversized := strings.Repeat("a", testMaxRequestBytes+1)
	record.Body().SetStr(oversized)
	request := plogotlp.NewExportRequestFromLogs(logs)
	_, err := client.Export(grpcAuthorized(t, cp), request)
	if got := status.Code(err); got != codes.ResourceExhausted {
		t.Fatalf("code = %s, want %s", got, codes.ResourceExhausted)
	}
	if len(recorder.received) != 0 {
		t.Fatalf("consumer received %d requests, want 0", len(recorder.received))
	}
}

func TestIngestFailuresStayDiagnosticWithoutFeedingBack(t *testing.T) {
	for _, transport := range []string{"HTTP", "gRPC"} {
		for _, failure := range []struct {
			name string
			auth bool
		}{{name: "storage"}, {name: "auth", auth: true}} {
			t.Run(transport+"/"+failure.name, func(t *testing.T) {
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
				if transport == "HTTP" {
					response := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t))
					if response.Code != http.StatusServiceUnavailable {
						t.Fatalf("failure status=%d", response.Code)
					}
				} else {
					_, err := grpcClient(t, service).Export(grpcAuthorized(t, cp), testLogsRequest())
					if status.Code(err) != codes.Unavailable {
						t.Fatalf("failure code=%v", err)
					}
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
				t.Logf(
					"%s %s outage: stdout preserves diagnostic, internal marker prevents re-ingestion",
					transport,
					failure.name,
				)
			})
		}
	}
}

func TestGRPCExportAnswers(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	client := grpcClient(t, service)
	logs := plog.NewLogs()
	addRecords(logs, testWorkspaceID, 1)
	addRecords(logs, testOtherWorkspaceID, 2)
	for _, encoding := range []string{"identity", gzipEncoding} {
		response, err := client.Export(grpcAuthorized(t, cp),
			plogotlp.NewExportRequestFromLogs(logs), grpc.UseCompressor(encoding))
		if err != nil {
			t.Fatalf("%s: %v", encoding, err)
		}
		if got := response.PartialSuccess().RejectedLogRecords(); got != 2 {
			t.Errorf("%s: rejected %d records, want 2", encoding, got)
		}
	}
	if got := len(recorder.received); got != 2 {
		t.Fatalf("stored %d requests, want 2", got)
	}

	recorder.err = errStorageDown
	_, err := client.Export(grpcAuthorized(t, cp), testLogsRequest())
	details := status.Convert(err).Details()
	if len(details) != 1 {
		t.Fatalf("details = %v, want a retry delay", details)
	}
	if retry, ok := details[0].(*errdetails.RetryInfo); !ok || !allowedRetryWait(retry.GetRetryDelay().AsDuration()) {
		t.Errorf("details = %v, want a retry delay of %s to %s", details, testRetryAfter/2, testRetryAfter)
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
