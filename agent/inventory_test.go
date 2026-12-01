package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/team-loco/loco/agent/pkg/buildwatch"
	"github.com/team-loco/loco/agent/pkg/cronwatch"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
)

const testSyncObjectID = "00000000-0000-0000-0000-000000000001"

type inventoryServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	received chan *agentv1.Inventory
}

func (s *inventoryServer) Sync(_ context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	inventory := &agentv1.Inventory{}
	for {
		msg, err := stream.Receive()
		if err != nil {
			return err
		}
		chunk := msg.GetInventoryChunk()
		inventory.BuildStartSequence = chunk.GetBuildStartSequence()
		inventory.Entries = append(inventory.Entries, chunk.GetEntries()...)
		inventory.Builds = append(inventory.Builds, chunk.GetBuilds()...)
		if chunk.GetComplete() {
			s.received <- inventory
			return stream.Send(&agentv1.SyncResponse{})
		}
	}
}

func TestInventoryFitsTheHTTPTransportAtOneHundredThousandPlacements(t *testing.T) {
	for _, count := range []int{0, 100000} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			inventory := &agentv1.Inventory{BuildStartSequence: 7}
			for i := range count {
				inventory.Entries = append(inventory.Entries, &agentv1.InventoryEntry{
					PlacementId: fmt.Sprintf("00000000-0000-0000-0000-%012d", i), Revision: 1,
				})
			}
			if count != 0 {
				for i := range 1001 {
					inventory.Builds = append(inventory.Builds, &agentv1.InventoryBuild{
						BuildId: fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
						Phase:   agentv1.BuildPhase_BUILD_PHASE_RUNNING,
					})
				}
				if size := proto.Size(inventoryRequest(inventory)); size <= 4<<20 {
					t.Fatalf("fixture size %d does not reproduce the transport failure", size)
				}
			}
			handler := &inventoryServer{received: make(chan *agentv1.Inventory, 1)}
			server := connect.NewServer()
			agentv1connect.RegisterAgentServiceHandler(server, handler)
			mux := http.NewServeMux()
			connecthttp.Mount(mux, server)
			srv := httptest.NewUnstartedServer(mux)
			srv.EnableHTTP2 = true
			srv.StartTLS()
			t.Cleanup(srv.Close)
			transport := connecthttp.NewTransport(srv.Client(), srv.URL)
			client := agentv1connect.NewAgentServiceClient(connect.NewClient(transport))
			stream, err := client.Sync(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = sendInventoryChunks(inventory, stream.Send)
			if err != nil {
				t.Fatalf("send inventory: %v", err)
			}
			if _, err = stream.Receive(); err != nil {
				t.Fatalf("receive inventory acknowledgment: %v", err)
			}
			if got := <-handler.received; !proto.Equal(got, inventory) {
				t.Fatal("HTTP inventory lost or duplicated placements or builds")
			}
			t.Logf("default 4 MiB transport accepted %d placements and %d builds", count, len(inventory.GetBuilds()))
		})
	}
}

func TestInventoryStopsAfterAFailedChunk(t *testing.T) {
	inventory := &agentv1.Inventory{Entries: make([]*agentv1.InventoryEntry, 3000)}
	for i := range inventory.GetEntries() {
		inventory.Entries[i] = &agentv1.InventoryEntry{PlacementId: testSyncObjectID, Revision: 1}
	}
	failed := errors.New("stream disconnected")
	calls := 0
	err := sendInventoryChunks(inventory, func(msg *agentv1.SyncRequest) error {
		calls++
		if msg.GetInventoryChunk().GetComplete() {
			t.Fatal("failed inventory was marked complete")
		}
		if calls == 2 {
			return failed
		}
		return nil
	})
	if !errors.Is(err, failed) || calls != 2 {
		t.Fatalf("send = %v after %d calls, want the second chunk's error", err, calls)
	}
}

func TestInventorySequencesProcessedBuildStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	a := &Agent{
		builds: buildwatch.Disabled{}, watcher: bootstrapWatcher(t, ctx, 0),
		crons: cronwatch.New(nil, testAgentNamespace),
	}
	session := &syncSession{outbound: make(chan *agentv1.SyncRequest), done: ctx.Done()}
	ops := make(chan *agentv1.SyncResponse)
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.runBuildOps(ctx, ops, session)
	}()
	t.Cleanup(func() { cancel(); <-done })
	start := func(sequence uint64) {
		ops <- &agentv1.SyncResponse{Message: &agentv1.SyncResponse_StartBuild{
			StartBuild: &agentv1.StartBuild{BuildId: testSyncObjectID, Sequence: sequence},
		}}
	}
	check := func(want uint64) {
		t.Helper()
		if err := a.sendInventory(ctx, session, func(inventory *agentv1.Inventory) error {
			if got := inventory.GetBuildStartSequence(); got != want {
				t.Fatalf("inventory sequence = %d, want %d", got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	start(1)
	check(0)
	<-session.outbound
	start(2)
	check(1)
	<-session.outbound
	start(3)
	check(2)
}
