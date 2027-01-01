package ingest

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"mime"
	"net/http"
	"os"
	"strconv"
	"time"

	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"golang.org/x/sync/semaphore"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	_ "google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"
)

const (
	LogsPath    = "/v1/logs"
	TracesPath  = "/v1/traces"
	MetricsPath = "/v1/metrics"

	protobufContentType = "application/x-protobuf"
	gzipEncoding        = "gzip"
	bodyReadTimeout     = 10 * time.Second

	authorizationHeader   = "Authorization"
	authorizationMetadata = "authorization"
	retryAfterHeader      = "Retry-After"
	feedbackLogAttribute  = "loco.telemetry.internal"

	tracerName          = "github.com/team-loco/loco/observability-proxy"
	writeSpanName       = "ingest.write"
	acceptedRecordsAttr = "loco.ingest.accepted_records"
	rejectedReasonAttr  = "loco.ingest.rejected."
)

var (
	errUnsupportedContentType = errors.New("unsupported content type")
	errUnsupportedEncoding    = errors.New("unsupported content encoding")
	errRequestTooLarge        = errors.New("request body too large")
	errInvalidRequest         = errors.New("invalid OTLP request")
	errStorageUnavailable     = errors.New("telemetry storage unavailable")
	errNotEncoded             = errors.New("message is not encoded")
	errBodyTimeout            = errors.New("request body not received in time")
)

type Consumers struct {
	Logs    consumer.Logs
	Traces  consumer.Traces
	Metrics consumer.Metrics
}

type Service struct {
	consumers        Consumers
	maxRequestBytes  int
	maxExpandedBytes int64
	maxReading       uint32
	bodyTimeout      time.Duration
	budget           budget
	gate             *Gate
	retryAfter       time.Duration
	telemetry        *Telemetry
	trustTraceParent bool
}

type ServiceConfig struct {
	MaxRequestBytes int
	// MaxExpandedBytes caps the memory of one request's rows, and of all rows being written at once.
	MaxExpandedBytes int64
	// MaxDecodedBytes caps the memory of the decoded requests that wait to be written.
	MaxDecodedBytes int64
	// MaxReading caps the requests being read at once, and those open on one gRPC connection.
	MaxReading uint32
	// MaxWait is the longest a request waits for room at each step.
	MaxWait time.Duration
	// RetryAfter is the longest wait, in whole seconds, that a refused sender is told.
	RetryAfter time.Duration
	// TrustTraceParent continues the trace in an HTTP request's traceparent header.
	TrustTraceParent bool
}

func NewService(consumers Consumers, gate *Gate, cfg ServiceConfig, telemetry *Telemetry) *Service {
	return &Service{
		consumers:        consumers,
		maxRequestBytes:  cfg.MaxRequestBytes,
		maxExpandedBytes: cfg.MaxExpandedBytes,
		maxReading:       cfg.MaxReading,
		bodyTimeout:      bodyReadTimeout,
		budget: budget{
			reading: semaphore.NewWeighted(int64(cfg.MaxReading)),
			decoded: semaphore.NewWeighted(cfg.MaxDecodedBytes),
			writing: semaphore.NewWeighted(cfg.MaxExpandedBytes),
			maxWait: cfg.MaxWait,
		},
		gate:             gate,
		retryAfter:       cfg.RetryAfter,
		telemetry:        telemetry,
		trustTraceParent: cfg.TrustTraceParent,
	}
}

type otlpRequest interface {
	UnmarshalProto(data []byte) error
}

type otlpResponse interface {
	MarshalProto() ([]byte, error)
}

// signal describes one OTLP signal so a single export path serves logs, traces and metrics.
type signal[Req otlpRequest, Resp otlpResponse, Payload any] struct {
	name        string
	signal      string
	message     protoreflect.MessageDescriptor
	newRequest  func() Req
	newResponse func() Resp
	payload     func(Req) Payload
	filter      func(*tenancyFilter, Payload)
	count       func(Payload) int
	size        func(Payload) int
	consume     func(context.Context, Payload) error
	reject      func(Resp, int64, string)
}

func (s *Service) logsSignal() signal[plogotlp.ExportRequest, plogotlp.ExportResponse, plog.Logs] {
	return signal[plogotlp.ExportRequest, plogotlp.ExportResponse, plog.Logs]{
		name:        "ingest.logs",
		signal:      "logs",
		message:     (&collogspb.ExportLogsServiceRequest{}).ProtoReflect().Descriptor(),
		newRequest:  plogotlp.NewExportRequest,
		newResponse: plogotlp.NewExportResponse,
		payload:     plogotlp.ExportRequest.Logs,
		filter:      (*tenancyFilter).logs,
		count:       plog.Logs.LogRecordCount,
		size:        (&plog.ProtoMarshaler{}).LogsSize,
		consume:     s.consumers.Logs.ConsumeLogs,
		reject: func(response plogotlp.ExportResponse, rejected int64, message string) {
			response.PartialSuccess().SetRejectedLogRecords(rejected)
			response.PartialSuccess().SetErrorMessage(message)
		},
	}
}

func (s *Service) tracesSignal() signal[ptraceotlp.ExportRequest, ptraceotlp.ExportResponse, ptrace.Traces] {
	return signal[ptraceotlp.ExportRequest, ptraceotlp.ExportResponse, ptrace.Traces]{
		name:        "ingest.traces",
		signal:      "traces",
		message:     (&coltracepb.ExportTraceServiceRequest{}).ProtoReflect().Descriptor(),
		newRequest:  ptraceotlp.NewExportRequest,
		newResponse: ptraceotlp.NewExportResponse,
		payload:     ptraceotlp.ExportRequest.Traces,
		filter:      (*tenancyFilter).traces,
		count:       ptrace.Traces.SpanCount,
		size:        (&ptrace.ProtoMarshaler{}).TracesSize,
		consume:     s.consumers.Traces.ConsumeTraces,
		reject: func(response ptraceotlp.ExportResponse, rejected int64, message string) {
			response.PartialSuccess().SetRejectedSpans(rejected)
			response.PartialSuccess().SetErrorMessage(message)
		},
	}
}

func (s *Service) metricsSignal() signal[pmetricotlp.ExportRequest, pmetricotlp.ExportResponse, pmetric.Metrics] {
	return signal[pmetricotlp.ExportRequest, pmetricotlp.ExportResponse, pmetric.Metrics]{
		name:        "ingest.metrics",
		signal:      "metrics",
		message:     (&colmetricspb.ExportMetricsServiceRequest{}).ProtoReflect().Descriptor(),
		newRequest:  pmetricotlp.NewExportRequest,
		newResponse: pmetricotlp.NewExportResponse,
		payload:     pmetricotlp.ExportRequest.Metrics,
		filter:      (*tenancyFilter).metrics,
		count:       pmetric.Metrics.DataPointCount,
		size:        (&pmetric.ProtoMarshaler{}).MetricsSize,
		consume:     s.consumers.Metrics.ConsumeMetrics,
		reject: func(response pmetricotlp.ExportResponse, rejected int64, message string) {
			response.PartialSuccess().SetRejectedDataPoints(rejected)
			response.PartialSuccess().SetErrorMessage(message)
		},
	}
}

// receive reads a request and decodes what fits the limit. It holds a budget until the function it returns is called.
func receive[Req otlpRequest](
	ctx context.Context,
	s *Service,
	message protoreflect.MessageDescriptor,
	read func() ([]byte, error),
	request Req,
) (cost, int64, func(), error) {
	finishReading, err := s.budget.take(ctx, s.budget.reading, 1)
	if err != nil {
		return cost{}, 0, nil, err
	}
	defer finishReading()
	body, err := read()
	if err != nil {
		return cost{}, 0, nil, err
	}
	body, size, dropped, err := limitRows(message, body, s.maxExpandedBytes)
	if err != nil {
		return cost{}, 0, nil, consumererror.NewPermanent(fmt.Errorf("measure request: %w", err))
	}
	release, err := s.budget.take(ctx, s.budget.decoded, size.own)
	if err != nil {
		return cost{}, 0, nil, err
	}
	decoded := false
	defer func() {
		if !decoded {
			release()
		}
	}()
	if err := request.UnmarshalProto(body); err != nil {
		return cost{}, 0, nil, consumererror.NewPermanent(fmt.Errorf("decode request: %w", err))
	}
	decoded = true
	return size, dropped, release, nil
}

// export stores the request that read returns.
func export[Req otlpRequest, Resp otlpResponse, Payload any](
	ctx context.Context,
	s *Service,
	sig signal[Req, Resp, Payload],
	admission *Admission,
	read func() ([]byte, error),
) (Resp, error) {
	request, response := sig.newRequest(), sig.newResponse()
	expansion, dropped, finishDecoded, err := receive(ctx, s, sig.message, read, request)
	if err != nil {
		return response, err
	}
	defer finishDecoded()
	started := time.Now()
	// The body arrives after admission, so the snapshot the records meet is reloaded once stale.
	if err := admission.refresh(ctx); err != nil {
		return response, err
	}
	payload := sig.payload(request)
	filter := newTenancyFilter(ctx, admission)
	sig.filter(filter, payload)
	if filter.err != nil {
		return response, filter.err
	}
	if dropped > 0 {
		filter.counts[rejectTooLarge] = dropped
	}
	records := sig.count(payload)
	if records > 0 {
		finishWriting, err := s.budget.take(ctx, s.budget.writing, expansion.expanded)
		if err != nil {
			return response, err
		}
		defer finishWriting()
		finishDecoded()
	}
	if rejected := filter.rejected(); rejected > 0 {
		sig.reject(response, rejected, filter.message())
	}
	size := sig.size(payload)
	// System telemetry may contain the proxy's own spans. Only batches with workload records or
	// rejected records produce telemetry, so exporting a span back through ingest ends here.
	tracer := trace.Tracer(tracenoop.Tracer{})
	var attrs []attribute.KeyValue
	if filter.workload || filter.rejected() > 0 {
		tracer = otel.Tracer(tracerName)
		attrs = ingestAttributes(records, filter)
	}
	ctx, span := tracer.Start(ctx, sig.name,
		trace.WithTimestamp(started), trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attrs...))
	defer span.End()
	if records > 0 {
		started := time.Now()
		err := write(ctx, tracer, func(ctx context.Context) error { return sig.consume(ctx, payload) })
		s.telemetry.written(ctx, admission.ClusterID, sig.signal, started, err)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(otelcodes.Error, "telemetry storage unavailable")
			return response, err
		}
	}
	s.telemetry.rejectedRecords(ctx, admission.ClusterID, filter.counts)
	s.telemetry.accepted(ctx, admission.ClusterID, sig.signal, records, size)
	return response, nil
}

// write runs consume, the storage write, in a child span tracer starts.
func write(ctx context.Context, tracer trace.Tracer, consume func(context.Context) error) error {
	ctx, span := tracer.Start(ctx, writeSpanName)
	defer span.End()
	err := consume(ctx)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(otelcodes.Error, err.Error())
	}
	return err
}

// ingestAttributes counts a batch's accepted records and its rejected records, in total and per reason.
func ingestAttributes(accepted int, filter *tenancyFilter) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, len(filter.counts)+2)
	attrs = append(attrs,
		attribute.Int(acceptedRecordsAttr, accepted), attribute.Int64(rejectedMetric, filter.rejected()))
	for reason, count := range filter.counts {
		attrs = append(attrs, attribute.Int64(rejectedReasonAttr+string(reason), count))
	}
	return attrs
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST "+LogsPath, exportHandler(s, s.logsSignal()))
	mux.Handle("POST "+TracesPath, exportHandler(s, s.tracesSignal()))
	mux.Handle("POST "+MetricsPath, exportHandler(s, s.metricsSignal()))
	if !s.trustTraceParent {
		return mux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func checkContentType(header string) error {
	mediaType, _, err := mime.ParseMediaType(header)
	if err != nil || mediaType != protobufContentType {
		return errUnsupportedContentType
	}
	return nil
}

// readBody reads and decompresses a body, which the client sends within bodyTimeout.
func (s *Service) readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	connection := http.NewResponseController(w)
	limited := connection.SetReadDeadline(time.Now().Add(s.bodyTimeout)) == nil
	var reader io.Reader
	switch r.Header.Get("Content-Encoding") {
	case "":
		reader = r.Body
	case gzipEncoding:
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, bodyError(err)
		}
		defer gz.Close()
		reader = gz
	default:
		return nil, consumererror.NewPermanent(errUnsupportedEncoding)
	}
	limit := int64(s.maxRequestBytes) + 1
	body, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return nil, bodyError(err)
	}
	if len(body) > s.maxRequestBytes {
		return nil, errRequestTooLarge
	}
	if limited {
		// The server also reads the unread rest of a body before it answers, so only a whole body ends the limit.
		if err := connection.SetReadDeadline(time.Time{}); err != nil {
			return nil, fmt.Errorf("end the read limit: %w", err)
		}
	}
	return body, nil
}

// bodyError reports a body that arrives too slowly as retryable, and any other as invalid.
func bodyError(err error) error {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("%w: %w", errBodyTimeout, err)
	}
	return consumererror.NewPermanent(fmt.Errorf("read body: %w", err))
}

func exportHandler[Req otlpRequest, Resp otlpResponse, Payload any](
	s *Service,
	sig signal[Req, Resp, Payload],
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := checkContentType(r.Header.Get("Content-Type")); err != nil {
			s.telemetry.refused(r.Context(), unverifiedSender, err)
			s.writeHTTPError(w, http.StatusUnsupportedMediaType, codes.InvalidArgument, err)
			return
		}
		admission, err := s.gate.Admit(r.Context(), r.Header.Get(authorizationHeader))
		if err != nil {
			s.writeFailure(r.Context(), w, senderOf(err), err)
			return
		}
		response, err := export(r.Context(), s, sig, admission, func() ([]byte, error) { return s.readBody(w, r) })
		if err != nil {
			s.writeFailure(r.Context(), w, admission.ClusterID, err)
			return
		}
		payload, err := response.MarshalProto()
		if err != nil {
			s.writeFailure(r.Context(), w, admission.ClusterID, fmt.Errorf("encode response: %w", err))
			return
		}
		w.Header().Set("Content-Type", protobufContentType)
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(payload); err != nil { //nolint:gosec // G705: an OTLP protobuf body, never HTML
			slog.WarnContext(r.Context(), "write OTLP response", "error", err, feedbackLogAttribute, true)
		}
	}
}

func publicError(err error) (int, codes.Code, error) {
	switch {
	case errors.Is(err, ErrUnauthenticated):
		return http.StatusUnauthorized, codes.Unauthenticated, ErrUnauthenticated
	case errors.Is(err, ErrClusterRevoked):
		return http.StatusForbidden, codes.PermissionDenied, ErrClusterRevoked
	case errors.Is(err, ErrTokenExpired):
		return http.StatusServiceUnavailable, codes.Unavailable, ErrTokenExpired
	case errors.Is(err, ErrAuthUnavailable):
		return http.StatusServiceUnavailable, codes.Unavailable, ErrAuthUnavailable
	case errors.Is(err, errBusy):
		return http.StatusServiceUnavailable, codes.Unavailable, errBusy
	case errors.Is(err, errBodyTimeout):
		return http.StatusServiceUnavailable, codes.Unavailable, errBodyTimeout
	case errors.Is(err, errRequestTooLarge):
		return http.StatusRequestEntityTooLarge, codes.InvalidArgument, errRequestTooLarge
	case consumererror.IsPermanent(err):
		return http.StatusBadRequest, codes.InvalidArgument, errInvalidRequest
	default:
		return http.StatusServiceUnavailable, codes.Unavailable, errStorageUnavailable
	}
}

// retryWait is a random number of whole seconds from half of retryAfter up to all of it.
func (s *Service) retryWait() time.Duration {
	longest := int64(s.retryAfter / time.Second)
	shorter := rand.Int64N(longest/2 + 1) //nolint:gosec // spreads senders; not a secret
	return time.Duration(longest-shorter) * time.Second
}

func failureStatus(code codes.Code, public error, retryWait time.Duration) *status.Status {
	failure := status.New(code, public.Error())
	if code != codes.Unavailable {
		return failure
	}
	withRetry, err := failure.WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(retryWait)})
	if err != nil {
		return failure
	}
	return withRetry
}

// logExportFailure reports ERROR unless the sentinel shows the client is at fault. A permanent
// consumer error stays ERROR: decoding and exporter failures both produce one, and the type
// cannot tell a bad payload from a rejected insert.
func logExportFailure(ctx context.Context, err, public error, attrs ...any) {
	level := slog.LevelError
	switch {
	case errors.Is(public, ErrUnauthenticated):
		level = slog.LevelDebug
	case errors.Is(public, ErrClusterRevoked):
		level = slog.LevelDebug
	case errors.Is(public, ErrTokenExpired):
		level = slog.LevelDebug
	case errors.Is(public, errRequestTooLarge):
		level = slog.LevelDebug
	case errors.Is(public, errBusy), errors.Is(public, errBodyTimeout):
		level = slog.LevelDebug
	}
	// The collector can be the failed sender even before authentication succeeds.
	// Keep ingestion diagnostics on stdout without recirculating them as telemetry.
	slog.Log(ctx, level, "OTLP export failed", append([]any{"error", err, feedbackLogAttribute, true}, attrs...)...)
}

func (s *Service) writeFailure(ctx context.Context, w http.ResponseWriter, cluster string, err error) {
	httpStatus, code, public := publicError(err)
	logExportFailure(ctx, err, public, "status", httpStatus)
	s.telemetry.refused(ctx, cluster, public)
	s.writeHTTPError(w, httpStatus, code, public)
}

func (s *Service) writeHTTPError(w http.ResponseWriter, httpStatus int, code codes.Code, public error) {
	retryWait := s.retryWait()
	payload, err := proto.Marshal(failureStatus(code, public, retryWait).Proto())
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", protobufContentType)
	if httpStatus == http.StatusServiceUnavailable {
		w.Header().Set(retryAfterHeader, strconv.Itoa(int(retryWait.Seconds())))
	}
	w.WriteHeader(httpStatus)
	if _, err := w.Write(payload); err != nil {
		slog.Warn("write OTLP error response", "error", err, feedbackLogAttribute, true)
	}
}

func (s *Service) grpcError(ctx context.Context, cluster string, err error) error {
	_, code, public := publicError(err)
	logExportFailure(ctx, err, public, "code", code.String())
	s.telemetry.refused(ctx, cluster, public)
	return failureStatus(code, public, s.retryWait()).Err()
}

func (s *Service) admitGRPC(ctx context.Context) (*Admission, error) {
	var authorization string
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if values := md.Get(authorizationMetadata); len(values) > 0 {
			authorization = values[0]
		}
	}
	return s.gate.Admit(ctx, authorization)
}

// grpcService serves one signal over gRPC. rawCodec leaves the request encoded until export limits it.
func grpcService[Req otlpRequest, Resp otlpResponse, Payload any](
	s *Service,
	sig signal[Req, Resp, Payload],
) *grpc.ServiceDesc {
	handle := func(_ any, ctx context.Context, decode func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		admission, err := s.admitGRPC(ctx)
		if err != nil {
			return nil, s.grpcError(ctx, senderOf(err), err)
		}
		response, err := export(ctx, s, sig, admission, func() ([]byte, error) {
			var body []byte
			decodeErr := decode(&body)
			return body, decodeErr
		})
		if err != nil {
			return nil, s.grpcError(ctx, admission.ClusterID, err)
		}
		return response.MarshalProto()
	}
	return &grpc.ServiceDesc{
		ServiceName: string(sig.message.ParentFile().Services().Get(0).FullName()),
		HandlerType: (*any)(nil),
		Methods:     []grpc.MethodDesc{{MethodName: "Export", Handler: handle}},
	}
}

// rawCodec passes messages as encoded bytes.
type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }

func (rawCodec) Marshal(message any) (mem.BufferSlice, error) {
	body, ok := message.([]byte)
	if !ok {
		return nil, fmt.Errorf("%w: %T", errNotEncoded, message)
	}
	return mem.BufferSlice{mem.SliceBuffer(body)}, nil
}

func (rawCodec) Unmarshal(data mem.BufferSlice, message any) error {
	body, ok := message.(*[]byte)
	if !ok {
		return fmt.Errorf("%w: %T", errNotEncoded, message)
	}
	*body = data.Materialize()
	return nil
}

func (s *Service) GRPCServer() *grpc.Server {
	// gRPC receives a message before its handler runs, so the open requests bound the messages in memory.
	server := grpc.NewServer(
		grpc.MaxRecvMsgSize(s.maxRequestBytes),
		grpc.MaxConcurrentStreams(s.maxReading),
		grpc.ForceServerCodecV2(rawCodec{}),
	)
	server.RegisterService(grpcService(s, s.logsSignal()), nil)
	server.RegisterService(grpcService(s, s.tracesSignal()), nil)
	server.RegisterService(grpcService(s, s.metricsSignal()), nil)
	return server
}
