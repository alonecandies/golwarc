package libs_test

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alonecandies/golwarc/libs"
	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	querypb "go.temporal.io/api/query/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/converter"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// fakeTemporal is an in-process frontend that records what the client sends.
type fakeTemporal struct {
	workflowservice.UnimplementedWorkflowServiceServer

	mu       sync.Mutex
	requests []proto.Message
	fail     error
}

// record keeps the request and returns the configured failure.
func (f *fakeTemporal) record(req proto.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	return f.fail
}

func (f *fakeTemporal) setFail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = err
}

func lastRequest[T proto.Message](t *testing.T, f *fakeTemporal) T {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if req, ok := f.requests[i].(T); ok {
			return req
		}
	}
	var zero T
	t.Fatalf("server never received a %T", zero)
	return zero
}

// decode returns the single string carried by a request payload.
func decode(t *testing.T, p *commonpb.Payloads) string {
	t.Helper()
	var out string
	if err := converter.GetDefaultDataConverter().FromPayloads(p, &out); err != nil {
		t.Fatalf("decode payloads: %v", err)
	}
	return out
}

func (f *fakeTemporal) StartWorkflowExecution(_ context.Context, req *workflowservice.StartWorkflowExecutionRequest) (*workflowservice.StartWorkflowExecutionResponse, error) {
	if err := f.record(req); err != nil {
		return nil, err
	}
	return &workflowservice.StartWorkflowExecutionResponse{RunId: "run-1", Started: true}, nil
}

func (f *fakeTemporal) GetWorkflowExecutionHistory(_ context.Context, req *workflowservice.GetWorkflowExecutionHistoryRequest) (*workflowservice.GetWorkflowExecutionHistoryResponse, error) {
	if err := f.record(req); err != nil {
		return nil, err
	}
	result, err := converter.GetDefaultDataConverter().ToPayloads("done")
	if err != nil {
		return nil, err
	}
	return &workflowservice.GetWorkflowExecutionHistoryResponse{History: &historypb.History{Events: []*historypb.HistoryEvent{{
		EventId:   5,
		EventType: enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_COMPLETED,
		Attributes: &historypb.HistoryEvent_WorkflowExecutionCompletedEventAttributes{
			WorkflowExecutionCompletedEventAttributes: &historypb.WorkflowExecutionCompletedEventAttributes{Result: result},
		},
	}}}}, nil
}

func (f *fakeTemporal) SignalWorkflowExecution(_ context.Context, req *workflowservice.SignalWorkflowExecutionRequest) (*workflowservice.SignalWorkflowExecutionResponse, error) {
	return &workflowservice.SignalWorkflowExecutionResponse{}, f.record(req)
}

func (f *fakeTemporal) SignalWithStartWorkflowExecution(_ context.Context, req *workflowservice.SignalWithStartWorkflowExecutionRequest) (*workflowservice.SignalWithStartWorkflowExecutionResponse, error) {
	if err := f.record(req); err != nil {
		return nil, err
	}
	return &workflowservice.SignalWithStartWorkflowExecutionResponse{RunId: "run-2"}, nil
}

func (f *fakeTemporal) QueryWorkflow(_ context.Context, req *workflowservice.QueryWorkflowRequest) (*workflowservice.QueryWorkflowResponse, error) {
	if err := f.record(req); err != nil {
		return nil, err
	}
	if req.GetQuery().GetQueryType() == "rejected" {
		return &workflowservice.QueryWorkflowResponse{QueryRejected: &querypb.QueryRejected{Status: enumspb.WORKFLOW_EXECUTION_STATUS_TERMINATED}}, nil
	}
	result, err := converter.GetDefaultDataConverter().ToPayloads("state")
	if err != nil {
		return nil, err
	}
	return &workflowservice.QueryWorkflowResponse{QueryResult: result}, nil
}

func (f *fakeTemporal) RequestCancelWorkflowExecution(_ context.Context, req *workflowservice.RequestCancelWorkflowExecutionRequest) (*workflowservice.RequestCancelWorkflowExecutionResponse, error) {
	return &workflowservice.RequestCancelWorkflowExecutionResponse{}, f.record(req)
}

func (f *fakeTemporal) TerminateWorkflowExecution(_ context.Context, req *workflowservice.TerminateWorkflowExecutionRequest) (*workflowservice.TerminateWorkflowExecutionResponse, error) {
	return &workflowservice.TerminateWorkflowExecutionResponse{}, f.record(req)
}

func (f *fakeTemporal) DescribeWorkflowExecution(_ context.Context, req *workflowservice.DescribeWorkflowExecutionRequest) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	if err := f.record(req); err != nil {
		return nil, err
	}
	return &workflowservice.DescribeWorkflowExecutionResponse{
		WorkflowExecutionInfo: &workflowpb.WorkflowExecutionInfo{HistoryLength: 9},
	}, nil
}

func newTemporal(t *testing.T, namespace string) (*fakeTemporal, *health.Server, *libs.TemporalClient) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	fake := &fakeTemporal{}
	healthSrv := health.NewServer()
	healthSrv.SetServingStatus("temporal.api.workflowservice.v1.WorkflowService", healthpb.HealthCheckResponse_SERVING)
	srv := grpc.NewServer()
	workflowservice.RegisterWorkflowServiceServer(srv, fake)
	healthpb.RegisterHealthServer(srv, healthSrv)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	client, err := libs.NewTemporalClient(libs.TemporalConfig{HostPort: ln.Addr().String(), Namespace: namespace})
	if err != nil {
		t.Fatalf("NewTemporalClient() error = %v", err)
	}
	t.Cleanup(client.Close)
	return fake, healthSrv, client
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestTemporal_StartAndResult(t *testing.T) {
	fake, _, client := newTemporal(t, "")
	ctx := testContext(t)

	run, err := client.StartWorkflow(ctx, "wf-1", "queue-a", "Crawl", "https://example.com")
	if err != nil {
		t.Fatalf("StartWorkflow() error = %v", err)
	}
	if run.GetID() != "wf-1" || run.GetRunID() != "run-1" {
		t.Errorf("run = %s/%s", run.GetID(), run.GetRunID())
	}
	req := lastRequest[*workflowservice.StartWorkflowExecutionRequest](t, fake)
	if req.Namespace != "default" {
		t.Errorf("namespace = %q, want default", req.Namespace)
	}
	if req.WorkflowId != "wf-1" || req.TaskQueue.GetName() != "queue-a" || req.WorkflowType.GetName() != "Crawl" {
		t.Errorf("start request = %v", req)
	}
	if got := decode(t, req.Input); got != "https://example.com" {
		t.Errorf("argument = %q", got)
	}

	var result string
	if err := client.GetWorkflowResult(ctx, "wf-1", "run-1", &result); err != nil || result != "done" {
		t.Errorf("GetWorkflowResult() = %q, %v", result, err)
	}
	history := lastRequest[*workflowservice.GetWorkflowExecutionHistoryRequest](t, fake)
	if history.Execution.GetWorkflowId() != "wf-1" || history.Execution.GetRunId() != "run-1" {
		t.Errorf("history requested for %v", history.Execution)
	}
}

func TestTemporal_SignalAndQuery(t *testing.T) {
	fake, _, client := newTemporal(t, "crawl-ns")
	ctx := testContext(t)

	if err := client.SignalWorkflow(ctx, "wf-1", "run-1", "pause", "now"); err != nil {
		t.Fatalf("SignalWorkflow() error = %v", err)
	}
	sig := lastRequest[*workflowservice.SignalWorkflowExecutionRequest](t, fake)
	if sig.Namespace != "crawl-ns" || sig.SignalName != "pause" || sig.WorkflowExecution.GetRunId() != "run-1" || decode(t, sig.Input) != "now" {
		t.Errorf("signal request = %v", sig)
	}

	run, err := client.SignalWithStartWorkflow(ctx, "wf-2", "add-url", "queue-b", "Crawl", "signal-arg", "workflow-arg")
	if err != nil || run.GetRunID() != "run-2" {
		t.Fatalf("SignalWithStartWorkflow() = %v, %v", run, err)
	}
	sws := lastRequest[*workflowservice.SignalWithStartWorkflowExecutionRequest](t, fake)
	if sws.WorkflowId != "wf-2" || sws.SignalName != "add-url" || sws.TaskQueue.GetName() != "queue-b" || sws.WorkflowType.GetName() != "Crawl" {
		t.Errorf("signal-with-start request = %v", sws)
	}
	if decode(t, sws.SignalInput) != "signal-arg" || decode(t, sws.Input) != "workflow-arg" {
		t.Error("signal and workflow arguments were mixed up")
	}

	got, err := client.QueryWorkflow(ctx, "wf-1", "run-1", "status", "verbose")
	if err != nil || got != "state" {
		t.Errorf("QueryWorkflow() = %v, %v", got, err)
	}
	query := lastRequest[*workflowservice.QueryWorkflowRequest](t, fake)
	if query.Query.GetQueryType() != "status" || decode(t, query.Query.GetQueryArgs()) != "verbose" {
		t.Errorf("query request = %v", query)
	}
}

func TestTemporal_CancelTerminateDescribe(t *testing.T) {
	fake, _, client := newTemporal(t, "")
	ctx := testContext(t)

	if err := client.CancelWorkflow(ctx, "wf-c", "run-c"); err != nil {
		t.Fatalf("CancelWorkflow() error = %v", err)
	}
	cancelReq := lastRequest[*workflowservice.RequestCancelWorkflowExecutionRequest](t, fake)
	if cancelReq.WorkflowExecution.GetWorkflowId() != "wf-c" || cancelReq.WorkflowExecution.GetRunId() != "run-c" {
		t.Errorf("cancel request = %v", cancelReq)
	}

	if err := client.TerminateWorkflow(ctx, "wf-t", "run-t", "stuck", "detail"); err != nil {
		t.Fatalf("TerminateWorkflow() error = %v", err)
	}
	term := lastRequest[*workflowservice.TerminateWorkflowExecutionRequest](t, fake)
	if term.WorkflowExecution.GetWorkflowId() != "wf-t" || term.Reason != "stuck" || decode(t, term.Details) != "detail" {
		t.Errorf("terminate request = %v", term)
	}

	desc, err := client.DescribeWorkflowExecution(ctx, "wf-d", "")
	if err != nil {
		t.Fatalf("DescribeWorkflowExecution() error = %v", err)
	}
	resp, ok := desc.(*workflowservice.DescribeWorkflowExecutionResponse)
	if !ok || resp.WorkflowExecutionInfo.GetHistoryLength() != 9 {
		t.Errorf("describe = %#v", desc)
	}
}

func TestTemporal_ServerErrorsAreReturned(t *testing.T) {
	fake, healthSrv, client := newTemporal(t, "")
	ctx := testContext(t)

	if err := client.CheckHealth(ctx); err != nil {
		t.Fatalf("CheckHealth() of a serving frontend = %v", err)
	}
	healthSrv.SetServingStatus("temporal.api.workflowservice.v1.WorkflowService", healthpb.HealthCheckResponse_NOT_SERVING)
	if err := client.CheckHealth(ctx); err == nil {
		t.Error("CheckHealth() must fail when the frontend is not serving")
	}

	// Not a retryable code, so each call fails at once.
	fake.setFail(status.Error(codes.PermissionDenied, "nope"))
	var out string
	for name, op := range map[string]func() error{
		"start":     func() error { _, err := client.StartWorkflow(ctx, "w", "q", "T"); return err },
		"result":    func() error { return client.GetWorkflowResult(ctx, "w", "r", &out) },
		"signal":    func() error { return client.SignalWorkflow(ctx, "w", "r", "s", nil) },
		"query":     func() error { _, err := client.QueryWorkflow(ctx, "w", "r", "q"); return err },
		"cancel":    func() error { return client.CancelWorkflow(ctx, "w", "r") },
		"terminate": func() error { return client.TerminateWorkflow(ctx, "w", "r", "x") },
		"schedule":  func() error { return client.ScheduleWorkflow(ctx, "s", "q", "T", time.Hour) },
	} {
		if err := op(); err == nil || !strings.Contains(err.Error(), "nope") {
			t.Errorf("%s error = %v, want the server's error", name, err)
		}
	}
}

func TestNewTemporalClient_Unreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	client, err := libs.NewTemporalClient(libs.TemporalConfig{HostPort: addr})
	if err == nil || !strings.Contains(err.Error(), "failed to create Temporal client") {
		t.Errorf("NewTemporalClient() = %v, %v, want a connection error", client, err)
	}
}
